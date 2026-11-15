package promapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxServerText bounds each piece of server-provided text quoted in an
	// error or warning.
	maxServerText = 300
	// maxErrorText bounds the whole text of an error or warning.
	maxErrorText = 1024
	// metadataBodyLimit bounds the metadata response, which is decoded as a
	// stream.
	metadataBodyLimit = 64 << 20
	// entryBudget is what one entry of a list in a response decoded whole
	// may take: a name or value of up to source.MaxNameBytes, its JSON, and
	// half as much again.
	entryBudget = 1536
	// bodySlack covers the envelope and the members outside the lists.
	bodySlack = 64 << 10
	// errorBodyLimit bounds how much of a non-200 response is read.
	errorBodyLimit = 64 << 10
)

var (
	// errTooLarge reports a response bigger than its guard allows.
	errTooLarge = errors.New("response body too large")
	// errNoTenant is the plain-text 401 "no org id" of a multi-tenant
	// backend (Grafana Mimir, Cortex) asked without a tenant.
	errNoTenant = errors.New(`the backend needs a tenant: pass --header "X-Scope-OrgID: <tenant>"`)
	// errCardinalityDisabled is Grafana Mimir's plain-text 400 for a tenant
	// whose cardinality API is off.
	errCardinalityDisabled = errors.New("cardinality analysis is disabled for the tenant")
)

// client sends the API calls. It holds no per-request state.
type client struct {
	http      *http.Client
	base      *url.URL
	userAgent string
}

// endpoint returns the URL of an API path below the base URL. Each element
// is one already-escaped path segment.
func (c *client) endpoint(query url.Values, elem ...string) string {
	u := c.base.JoinPath(elem...)
	u.RawQuery = query.Encode()
	return u.String()
}

// do sends one request, a form POST when form is non-nil, and returns the
// response only when its status is 200. The caller closes the body.
func (c *client) do(ctx context.Context, method, target string, form url.Values) (*http.Response, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, transportError{err}
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	return nil, fmt.Errorf("%s %s: %w", method, req.URL.EscapedPath(), statusError(resp))
}

// apiEnvelope holds the members every API response shares.
type apiEnvelope struct {
	Status    string `json:"status"`
	ErrorType string `json:"errorType"`
	Error     string `json:"error"`
}

// httpError is a non-200 response.
type httpError struct {
	code   int
	detail string // from the JSON error envelope, sanitised
	known  error  // a recognised plain-text answer
}

func (e *httpError) Error() string {
	switch {
	case e.known != nil:
		return fmt.Sprintf("HTTP %d: %v", e.code, e.known)
	case e.detail != "":
		return fmt.Sprintf("HTTP %d: %s", e.code, e.detail)
	}
	return fmt.Sprintf("HTTP %d %s", e.code, http.StatusText(e.code))
}

func (e *httpError) Unwrap() error { return e.known }

// transportError is a request that got no HTTP response: the connection,
// TLS or the wait for the headers failed, or the context ended.
type transportError struct{ err error }

func (e transportError) Error() string { return e.err.Error() }
func (e transportError) Unwrap() error { return e.err }

// isNotFound reports a 404 response anywhere in err's chain.
func isNotFound(err error) bool {
	var he *httpError
	return errors.As(err, &he) && he.code == http.StatusNotFound
}

// statusError describes a non-200 response from its JSON error envelope, a
// recognised plain-text answer, or the status code alone. Plain text is
// matched, never quoted, and the reason phrase is not used: both are
// server-provided text.
func statusError(resp *http.Response) error {
	e := &httpError{code: resp.StatusCode}
	b, err := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit))
	if err != nil {
		return e
	}
	var env apiEnvelope
	switch body := string(b); {
	case e.code == http.StatusUnauthorized && strings.Contains(body, "no org id"):
		e.known = errNoTenant
	case e.code == http.StatusBadRequest && strings.Contains(body, "cardinality analysis is disabled"):
		e.known = errCardinalityDisabled
	case json.Unmarshal(b, &env) == nil && (env.ErrorType != "" || env.Error != ""):
		e.detail = errorText(&env)
	}
	return e
}

// apiStatusError describes a response whose status member is not "success".
func apiStatusError(env *apiEnvelope) error {
	if env.ErrorType == "" && env.Error == "" {
		return fmt.Errorf("API status %q", sanitize(env.Status))
	}
	return fmt.Errorf("API status %q: %s", sanitize(env.Status), errorText(env))
}

func errorText(env *apiEnvelope) string {
	if env.ErrorType == "" {
		return sanitize(env.Error)
	}
	return sanitize(env.ErrorType) + ": " + sanitize(env.Error)
}

// response is a whole API response.
type response[T any] struct {
	apiEnvelope
	Warnings []string `json:"warnings"`
	Data     T        `json:"data"`
}

// bodyLimit is the read limit of a response decoded whole that holds at most
// the given number of list entries, as the request asked for. Decoding
// takes a multiple of it in memory, so it is sized per call rather than
// once for all.
func bodyLimit(entries int) int64 {
	if entries >= (math.MaxInt64-bodySlack)/entryBudget {
		return math.MaxInt64
	}
	return int64(entries)*entryBudget + bodySlack
}

// getJSON sends a GET request and decodes the data member of its response,
// read through at most limit bytes.
func getJSON[T any](ctx context.Context, c *client, target string, limit int64) (T, error) {
	r, err := getResponse[T](ctx, c, target, limit)
	return r.Data, err
}

// getResponse is getJSON returning the warnings too.
func getResponse[T any](ctx context.Context, c *client, target string, limit int64) (response[T], error) {
	var r response[T]
	resp, err := c.do(ctx, http.MethodGet, target, nil)
	if err != nil {
		return r, err
	}
	defer func() { _ = resp.Body.Close() }()
	dec := json.NewDecoder(newBoundedReader(resp.Body, limit, limit))
	// A type error in data still fills the envelope, and an API error
	// explains it better than the decode error does.
	err = dec.Decode(&r)
	switch {
	case r.Status != "success" && (err == nil || r.Status != ""):
		return response[T]{}, apiStatusError(&r.apiEnvelope)
	case err != nil:
		return response[T]{}, fmt.Errorf("decode response: %w", err)
	}
	return r, nil
}

// getObject sends a GET request and decodes its whole body, which carries
// no API envelope (Grafana Mimir's cardinality API), read through at most
// limit bytes.
func getObject[T any](ctx context.Context, c *client, target string, limit int64) (T, error) {
	var v T
	resp, err := c.do(ctx, http.MethodGet, target, nil)
	if err != nil {
		return v, err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(newBoundedReader(resp.Body, limit, limit)).Decode(&v); err != nil {
		var zero T
		return zero, fmt.Errorf("decode response: %w", err)
	}
	return v, nil
}

// noRedirects returns a copy of c that never follows a redirect. A followed
// redirect would leave the fixed list of calls (a 303 turns the series POST
// into a GET without parameters, possibly to another host), so a 3xx is
// reported as an HTTP error instead.
func noRedirects(c *http.Client) *http.Client {
	cp := *c
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cp
}

// boundedReader fails once more than limit bytes have been read, or more than
// window bytes since the last reset. The window bounds the memory a single
// JSON value can pin while a decoder buffers it.
type boundedReader struct {
	r             io.Reader
	limit, window int64
	left, wleft   int64
}

func newBoundedReader(r io.Reader, limit, window int64) *boundedReader {
	b := &boundedReader{r: r, limit: limit, window: window, left: limit + 1}
	b.reset()
	return b
}

// reset starts a new window.
func (b *boundedReader) reset() { b.wleft = b.window + 1 }

func (b *boundedReader) Read(p []byte) (int, error) {
	if err := b.exceeded(); err != nil {
		return 0, err
	}
	if room := min(b.left, b.wleft); int64(len(p)) > room {
		p = p[:room]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	b.wleft -= int64(n)
	if exceeded := b.exceeded(); exceeded != nil {
		return n, exceeded
	}
	return n, err
}

func (b *boundedReader) exceeded() error {
	if b.left <= 0 {
		return fmt.Errorf("%w: more than %d bytes", errTooLarge, b.limit)
	}
	if b.wleft <= 0 {
		return fmt.Errorf("%w: one JSON value exceeds %d bytes", errTooLarge, b.window)
	}
	return nil
}

// sanitize makes server-provided text safe to show: control and format
// characters (terminal escapes, bidi overrides, line separators) become
// spaces, invalid UTF-8 becomes U+FFFD, and the result is cut to
// maxServerText bytes on a rune boundary.
func sanitize(s string) string { return clip(s, maxServerText) }

// clip replaces control characters like sanitize and cuts to n bytes.
func clip(s string, n int) string {
	s = replaceControl(s)
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// boundedError keeps an error's chain but bounds and cleans its text, which
// may quote server bytes this package did not produce (transport and JSON
// decoder errors).
type boundedError struct{ err error }

func (e boundedError) Error() string { return clip(e.err.Error(), maxErrorText) }
func (e boundedError) Unwrap() error { return e.err }

func replaceControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s)
}

// pathSegment escapes s as one URL path segment. "." and ".." are escaped
// too: left alone, path cleaning would resolve them and the request would
// reach a different endpoint.
func pathSegment(s string) string {
	e := url.PathEscape(s)
	if e == "." || e == ".." {
		return strings.ReplaceAll(e, ".", "%2E")
	}
	return e
}
