package config

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// maxRedirects is how many redirects one request follows: six requests
	// at most.
	maxRedirects        = 5
	maxIdleConnsPerHost = 32
	maxCABytes          = 1 << 20
)

// HTTP configures the client built by NewHTTPClient.
type HTTP struct {
	// Timeout bounds the wait for the response headers and the longest a
	// read of the response body may stall. It does not bound a body that
	// keeps arriving, so a large response is never cut off for being large.
	// Zero means no timeout.
	Timeout time.Duration
	// BearerToken, when set, is sent as "Authorization: Bearer <token>".
	BearerToken string
	// BasicUser and BasicPassword, when BasicUser is set, are sent as HTTP
	// basic authentication.
	BasicUser     string
	BasicPassword string
	// Headers are added to every request.
	Headers []Header
	// CAFile is a PEM bundle trusted in addition to the system roots.
	CAFile string
	// InsecureSkipVerify disables TLS certificate verification.
	InsecureSkipVerify bool
}

// NewHTTPClient builds a client that applies the settings to every request.
func NewHTTPClient(h HTTP) (*http.Client, error) {
	if err := h.Validate(); err != nil {
		return nil, err
	}
	tlsConfig, err := h.tlsConfig()
	if err != nil {
		return nil, err
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("http.DefaultTransport is a %T, not an *http.Transport", http.DefaultTransport)
	}
	tr := base.Clone()
	tr.MaxIdleConnsPerHost = maxIdleConnsPerHost
	tr.TLSClientConfig = tlsConfig
	tr.ResponseHeaderTimeout = h.Timeout
	return &http.Client{
		Transport: &authTransport{
			next:     tr,
			headers:  slices.Clone(h.Headers),
			bearer:   h.BearerToken,
			user:     h.BasicUser,
			password: h.BasicPassword,
			stall:    h.Timeout,
		},
		CheckRedirect: sameOrigin,
	}, nil
}

// Validate checks the settings without reading any file. It never puts a
// credential in an error.
func (h *HTTP) Validate() error {
	switch {
	case h.Timeout < 0:
		return errors.New("http: timeout must not be negative")
	case h.BearerToken != "" && h.BasicUser != "":
		return errors.New("http: bearer token and basic auth are mutually exclusive")
	case h.BasicPassword != "" && h.BasicUser == "":
		return errors.New("http: basic auth password requires a user")
	case hasControl(h.BearerToken):
		return errors.New("http: bearer token contains a control character")
	case hasControl(h.BasicUser):
		return errors.New("http: basic auth user contains a control character")
	case strings.Contains(h.BasicUser, ":"):
		return errors.New("http: basic auth user must not contain ':'")
	case hasControl(h.BasicPassword):
		return errors.New("http: basic auth password contains a control character")
	}
	for i, hd := range h.Headers {
		if err := hd.validate(); err != nil {
			return fmt.Errorf("http: header %d: %w", i+1, err)
		}
	}
	return nil
}

func (h *HTTP) tlsConfig() (*tls.Config, error) {
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: h.InsecureSkipVerify, //nolint:gosec // G402: explicit operator opt-in, off by default.
	}
	if h.CAFile == "" {
		return cfg, nil
	}
	bundle, err := readFile(h.CAFile, maxCABytes)
	if err != nil {
		return nil, fmt.Errorf("http: CA file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(bundle) {
		return nil, fmt.Errorf("http: CA file %s contains no PEM certificate", h.CAFile)
	}
	cfg.RootCAs = pool
	return cfg, nil
}

// authTransport adds the configured headers and credentials to a copy of
// every request.
type authTransport struct {
	next     http.RoundTripper
	headers  []Header
	bearer   string
	user     string
	password string
	// stall is the longest one read of a response body may block.
	stall time.Duration
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Hand an invalid request on unchanged, so the transport reports it and
	// no credentials are attached to it.
	if req.URL == nil || req.Header == nil {
		return t.next.RoundTrip(req)
	}
	// The request gets its own cancellation so that a stalled body can be
	// abandoned; the body's Close releases it.
	ctx, cancel := context.WithCancel(req.Context())
	out := req.Clone(ctx)
	for _, h := range t.headers {
		out.Header.Set(h.Name, h.Value)
	}
	// Credentials go last so that an extra header cannot replace them.
	switch {
	case t.bearer != "":
		out.Header.Set("Authorization", "Bearer "+t.bearer)
	case t.user != "":
		out.SetBasicAuth(t.user, t.password)
	}
	resp, err := t.next.RoundTrip(out)
	if err != nil || resp == nil {
		cancel()
		return resp, err
	}
	resp.Request = req // do not hand the credentialed copy to callers
	resp.Body = &watchedBody{ReadCloser: resp.Body, stall: t.stall, cancel: cancel}
	return resp, nil
}

// watchedBody abandons a response whose body stops arriving. Only the time
// spent waiting inside a read counts: a consumer that is slow to ask for
// more is not a stalled server.
type watchedBody struct {
	io.ReadCloser
	stall   time.Duration
	cancel  context.CancelFunc
	stalled atomic.Bool
}

func (b *watchedBody) Read(p []byte) (int, error) {
	if b.stall <= 0 {
		return b.ReadCloser.Read(p)
	}
	timer := time.AfterFunc(b.stall, func() {
		b.stalled.Store(true)
		b.cancel()
	})
	n, err := b.ReadCloser.Read(p)
	timer.Stop()
	if err != nil && b.stalled.Load() {
		return n, fmt.Errorf("no data received for %s: %w", b.stall, err)
	}
	return n, err
}

func (b *watchedBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// sameOrigin refuses redirects that leave the first request's scheme and
// host: authTransport adds credentials to every request it sees, so a
// cross-host redirect would hand them to another server. Errors name hosts,
// never full URLs, which may carry tokens in their query; hosts are quoted
// because the redirect target comes from the server.
func sameOrigin(req *http.Request, via []*http.Request) error {
	// via holds the requests already sent, so five redirects followed is six.
	if len(via) > maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	first := via[0].URL
	if req.URL.Scheme != first.Scheme || req.URL.Host != first.Host {
		return fmt.Errorf("refusing redirect from %q to %q: credentials are sent to the original host only",
			first.Scheme+"://"+first.Host, req.URL.Scheme+"://"+req.URL.Host)
	}
	return nil
}
