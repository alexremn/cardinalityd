package promapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	// smallBodyLimit bounds every response that is decoded whole.
	smallBodyLimit = 64 << 20
	// errorBodyLimit bounds how much of a non-200 response is read.
	errorBodyLimit = 64 << 10
)

// errTooLarge reports a response bigger than its guard allows.
var errTooLarge = errors.New("response body too large")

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
		return nil, err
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

// statusError describes a non-200 response from its JSON error envelope, or
// from the status code alone when the body is not one. The reason phrase is
// not used: it is server-provided text too.
func statusError(resp *http.Response) error {
	b, err := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit))
	var env apiEnvelope
	if err == nil && json.Unmarshal(b, &env) == nil && (env.ErrorType != "" || env.Error != "") {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, errorText(&env))
	}
	return fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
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

// getJSON sends a GET request and decodes the data member of its response,
// read through the small-body guard.
func getJSON[T any](ctx context.Context, c *client, target string) (T, error) {
	var zero T
	resp, err := c.do(ctx, http.MethodGet, target, nil)
	if err != nil {
		return zero, err
	}
	defer func() { _ = resp.Body.Close() }()
	var env struct {
		apiEnvelope
		Data T `json:"data"`
	}
	dec := json.NewDecoder(newBoundedReader(resp.Body, smallBodyLimit, smallBodyLimit))
	// A type error in data still fills the envelope, and an API error
	// explains it better than the decode error does.
	err = dec.Decode(&env)
	switch {
	case env.Status != "success" && (err == nil || env.Status != ""):
		return zero, apiStatusError(&env.apiEnvelope)
	case err != nil:
		return zero, fmt.Errorf("decode response: %w", err)
	}
	return env.Data, nil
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
