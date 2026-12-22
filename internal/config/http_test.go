package config

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// seen is what a test server observed for one request.
type seen struct {
	path   string
	header http.Header
}

// recorder collects requests on the server side; handlers run on other
// goroutines, hence the lock.
type recorder struct {
	mu   sync.Mutex
	reqs []seen
}

func (r *recorder) add(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, seen{path: req.URL.Path, header: req.Header.Clone()})
}

func (r *recorder) all() []seen {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]seen(nil), r.reqs...)
}

func respond(rec *recorder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		w.WriteHeader(http.StatusNoContent)
	}
}

func newServer(t *testing.T, useTLS bool, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // silence expected TLS handshake failures
	if useTLS {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	return srv
}

func mustClient(t *testing.T, h HTTP) *http.Client {
	t.Helper()
	c, err := NewHTTPClient(h)
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	return c
}

func get(t *testing.T, c *http.Client, target string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

func basic(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

func TestNewHTTPClient_AppliesCredentialsAndHeaders(t *testing.T) {
	tests := []struct {
		name     string
		cfg      HTTP
		wantAuth string
		want     map[string]string
	}{
		{"bearer token", HTTP{BearerToken: "tok-1"}, "Bearer tok-1", nil},
		{"basic auth", HTTP{BasicUser: "alice", BasicPassword: "pw"}, basic("alice", "pw"), nil},
		{"basic auth without password", HTTP{BasicUser: "alice"}, basic("alice", ""), nil},
		{"extra headers", HTTP{Headers: []Header{{"X-Scope", "t1"}, {"X-Other", "2"}}}, "", map[string]string{"X-Scope": "t1", "X-Other": "2"}},
		{"later extra header with the same name wins", HTTP{Headers: []Header{{"X-A", "1"}, {"x-a", "2"}}}, "", map[string]string{"X-A": "2"}},
		{"bearer beats an extra Authorization header", HTTP{BearerToken: "good", Headers: []Header{{"Authorization", "Bearer evil"}}}, "Bearer good", nil},
		{"basic beats an extra Authorization header", HTTP{BasicUser: "u", BasicPassword: "p", Headers: []Header{{"authorization", "Bearer evil"}}}, basic("u", "p"), nil},
		{"extra Authorization header without credentials", HTTP{Headers: []Header{{"Authorization", "Custom x"}}}, "Custom x", nil},
		{"no credentials", HTTP{}, "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			rec := &recorder{}
			srv := newServer(t, false, respond(rec))
			c := mustClient(t, tt.cfg)

			// Act
			err := get(t, c, srv.URL+"/x")

			// Assert
			if err != nil {
				t.Fatalf("GET error = %v", err)
			}
			got := rec.all()
			if len(got) != 1 {
				t.Fatalf("server saw %d requests, want 1", len(got))
			}
			if a := got[0].header.Get("Authorization"); a != tt.wantAuth {
				t.Errorf("server saw Authorization %q, want %q", a, tt.wantAuth)
			}
			if n := len(got[0].header.Values("Authorization")); n > 1 {
				t.Errorf("server saw %d Authorization headers", n)
			}
			for k, v := range tt.want {
				if vs := got[0].header.Values(k); len(vs) != 1 || vs[0] != v {
					t.Errorf("server saw %s = %q, want [%q]", k, vs, v)
				}
			}
		})
	}
}

func TestNewHTTPClient_DoesNotMutateCallerRequest(t *testing.T) {
	// Arrange
	rec := &recorder{}
	srv := newServer(t, false, respond(rec))
	c := mustClient(t, HTTP{BearerToken: "tok", Headers: []Header{{"X-Extra", "1"}}})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Caller", "kept")
	before := req.Header.Clone()

	// Act
	resp, err := c.Do(req)

	// Assert
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	resp.Body.Close()
	if resp.Request != req {
		t.Error("resp.Request is not the caller's request; the credentialed copy is exposed")
	}
	if !maps.EqualFunc(req.Header, before, func(a, b []string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }) {
		t.Errorf("caller's header changed to %v, was %v", req.Header, before)
	}
	got := rec.all()
	if len(got) != 1 || got[0].header.Get("X-Caller") != "kept" || got[0].header.Get("Authorization") != "Bearer tok" {
		t.Errorf("server saw %+v", got)
	}
}

func TestNewHTTPClient_TimeoutFires(t *testing.T) {
	// Arrange
	release := make(chan struct{})
	srv := newServer(t, false, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	t.Cleanup(func() { close(release) })
	c := mustClient(t, HTTP{Timeout: 50 * time.Millisecond})

	// Act
	err := get(t, c, srv.URL)

	// Assert
	var ue *url.Error
	if !errors.As(err, &ue) || !ue.Timeout() {
		t.Errorf("GET error = %v, want a timeout", err)
	}
}

func TestNewHTTPClient_CAFileTrustsServer(t *testing.T) {
	// Arrange
	rec := &recorder{}
	srv := newServer(t, true, respond(rec))
	caFile := writeTemp(t, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))

	// Act
	untrustedErr := get(t, mustClient(t, HTTP{}), srv.URL)
	trustedErr := get(t, mustClient(t, HTTP{CAFile: caFile}), srv.URL)

	// Assert
	var verr *tls.CertificateVerificationError
	if !errors.As(untrustedErr, &verr) {
		t.Errorf("without CA file: error = %v, want certificate verification error", untrustedErr)
	}
	if trustedErr != nil {
		t.Errorf("with CA file: error = %v", trustedErr)
	}
}

func TestNewHTTPClient_InsecureSkipVerify(t *testing.T) {
	rec := &recorder{}
	srv := newServer(t, true, respond(rec))

	err := get(t, mustClient(t, HTTP{InsecureSkipVerify: true}), srv.URL)

	if err != nil {
		t.Errorf("GET error = %v", err)
	}
}

func TestNewHTTPClient_TransportSettings(t *testing.T) {
	// Act
	c := mustClient(t, HTTP{Timeout: 3 * time.Second})

	// Assert
	if c.Timeout != 0 {
		t.Errorf("Client.Timeout = %v, want 0: it would cut off a large streamed body", c.Timeout)
	}
	at, ok := c.Transport.(*authTransport)
	if !ok {
		t.Fatalf("Transport is %T", c.Transport)
	}
	tr, ok := at.next.(*http.Transport)
	if !ok {
		t.Fatalf("inner transport is %T", at.next)
	}
	if tr.MaxIdleConnsPerHost != 32 {
		t.Errorf("MaxIdleConnsPerHost = %d", tr.MaxIdleConnsPerHost)
	}
	if tr.ResponseHeaderTimeout != 3*time.Second {
		t.Errorf("ResponseHeaderTimeout = %v, want the configured timeout", tr.ResponseHeaderTimeout)
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion != tls.VersionTLS12 || tr.TLSClientConfig.InsecureSkipVerify {
		t.Errorf("TLSClientConfig = %+v", tr.TLSClientConfig)
	}
	if tr.Proxy == nil || !tr.ForceAttemptHTTP2 {
		t.Error("clone lost the default proxy or HTTP/2 settings")
	}
	if def := http.DefaultTransport.(*http.Transport); def == tr || def.MaxIdleConnsPerHost == 32 {
		t.Error("http.DefaultTransport was modified")
	}
}

func TestNewHTTPClient_KeepsHTTP2(t *testing.T) {
	// Arrange
	protos := make(chan int, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protos <- r.ProtoMajor
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	c := mustClient(t, HTTP{InsecureSkipVerify: true})

	// Act
	err := get(t, c, srv.URL)

	// Assert
	if err != nil {
		t.Fatalf("GET error = %v", err)
	}
	if got := <-protos; got != 2 {
		t.Errorf("server saw HTTP/%d, want HTTP/2", got)
	}
}

func TestNewHTTPClient_LeavesInvalidRequestUntouched(t *testing.T) {
	// Arrange
	c := mustClient(t, HTTP{BearerToken: "tok"})
	u, _ := url.Parse("http://127.0.0.1:1/")
	req := &http.Request{Method: http.MethodGet, URL: u}

	// Act
	resp, err := c.Transport.RoundTrip(req)

	// Assert
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil {
		t.Fatal("RoundTrip() accepted a request without a header map")
	}
	if req.Header != nil {
		t.Errorf("request header was set to %v", req.Header)
	}
}

func TestNewHTTPClient_RejectsInvalidSettings(t *testing.T) {
	const hidden = "zz-hidden-zz"
	garbageCA := writeTemp(t, "not a certificate\n")
	tests := []struct {
		name string
		cfg  HTTP
		want string
	}{
		{"bearer and basic", HTTP{BearerToken: "t", BasicUser: "u"}, "mutually exclusive"},
		{"password without user", HTTP{BasicPassword: hidden}, "user"},
		{"negative timeout", HTTP{Timeout: -time.Second}, "timeout"},
		{"bad header name", HTTP{Headers: []Header{{"Bad Name", hidden}}}, "header 1"},
		{"host header", HTTP{Headers: []Header{{"X-Ok", "1"}, {"host", hidden}}}, "header 2"},
		{"header CRLF", HTTP{Headers: []Header{{"X-A", hidden + "\r\nX-B: injected"}}}, "control character"},
		{"token with control character", HTTP{BearerToken: hidden + "\n"}, "bearer token"},
		{"password with control character", HTTP{BasicUser: "u", BasicPassword: hidden + "\x00"}, "password"},
		{"user with control character", HTTP{BasicUser: hidden + "\x1b"}, "user"},
		{"user with colon", HTTP{BasicUser: "a:" + hidden}, "':'"},
		{"missing CA file", HTTP{CAFile: "/nonexistent/ca.pem"}, "CA file"},
		{"garbage CA file", HTTP{CAFile: garbageCA}, "no PEM certificate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := NewHTTPClient(tt.cfg)

			if err == nil {
				t.Fatalf("NewHTTPClient() = %v, want error", c)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err, tt.want)
			}
			if strings.Contains(err.Error(), hidden) {
				t.Errorf("error %q leaks a credential", err)
			}
		})
	}
}

func TestNewHTTPClient_SteadyBodyOutlastsTheTimeout(t *testing.T) {
	// Arrange: the body takes twice the timeout in total, but never stalls
	// for long. A large response must not fail for being large. Each gap is
	// a twentieth of the timeout, so a loaded runner does not fail it.
	const chunks = 40
	srv := newServer(t, false, func(w http.ResponseWriter, _ *http.Request) {
		for range chunks {
			fmt.Fprint(w, "chunk\n")
			w.(http.Flusher).Flush()
			time.Sleep(25 * time.Millisecond)
		}
	})
	c := mustClient(t, HTTP{Timeout: 500 * time.Millisecond})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)

	// Assert
	if err != nil || len(body) != chunks*len("chunk\n") {
		t.Errorf("read %d bytes, error %v; want the whole body", len(body), err)
	}
}

func TestNewHTTPClient_StalledBodyTimesOut(t *testing.T) {
	// Arrange: headers and a first chunk arrive, then nothing.
	srv := newServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "first")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	// A second, not less: the headers must beat it on a loaded runner.
	c := mustClient(t, HTTP{Timeout: time.Second})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	start := time.Now()
	_, err = io.ReadAll(resp.Body)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no data received for 1s") {
		t.Errorf("error = %v, want the stall reported", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("gave up after %s, want about the timeout", elapsed)
	}
}

func TestNewHTTPClient_SlowConsumerIsNotAStall(t *testing.T) {
	// Arrange: the server sends everything at once; the reader pauses
	// between reads for longer than the timeout.
	srv := newServer(t, false, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, strings.Repeat("x", 1<<16))
	})
	// The headers must beat the timeout on a loaded runner; the pause below
	// is three times it.
	c := mustClient(t, HTTP{Timeout: 500 * time.Millisecond})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	total := 0
	buf := make([]byte, 1<<12)
	for {
		n, err := resp.Body.Read(buf)
		total += n
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read failed after %d bytes: %v", total, err)
		}
		if total == n { // pause once, after the first read
			time.Sleep(1500 * time.Millisecond)
		}
	}

	// Assert
	if total != 1<<16 {
		t.Errorf("read %d bytes, want %d", total, 1<<16)
	}
}
