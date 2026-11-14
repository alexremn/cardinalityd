package scrape

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"unicode"
)

const (
	// acceptHeader is what Prometheus 3.x sends by default, minus protobuf.
	acceptHeader = "application/openmetrics-text;version=1.0.0;escaping=allow-utf-8;q=0.7," +
		"application/openmetrics-text;version=0.0.1;q=0.6," +
		"text/plain;version=1.0.0;escaping=allow-utf-8;q=0.5," +
		"text/plain;version=0.0.4;q=0.4,*/*;q=0.3"
	openMetricsType = "application/openmetrics-text; version=1.0.0; charset=utf-8"
	textType        = "text/plain; version=0.0.4; charset=utf-8"
	// maxQuoteBytes bounds how much untrusted input an error or warning
	// repeats.
	maxQuoteBytes = 256
)

// read returns the exposition and its content type.
func (s *Source) read(ctx context.Context) (body []byte, contentType string, err error) {
	if s.isURL {
		return s.fetch(ctx)
	}
	r := s.stdin
	if s.target != stdinTarget {
		f, err := os.Open(s.target)
		if err != nil {
			return nil, "", fmt.Errorf("read exposition: %w", err)
		}
		defer f.Close()
		r = f
	}
	body, err = readContext(ctx, r, s.maxBody)
	if err != nil {
		return nil, "", err
	}
	body, contentType = sniff(body)
	return body, contentType, nil
}

// readContext is readLimited that returns once ctx ends, even while a pipe
// or terminal withholds EOF.
// ponytail: the abandoned read lives on until the reader returns (a file
// when the caller closes it, stdin at the latest at exit); interrupting it
// would take OS-specific read deadlines.
func readContext(ctx context.Context, r io.Reader, limit int64) ([]byte, error) {
	type result struct {
		body []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		body, err := readLimited(r, limit)
		done <- result{body, err}
	}()
	select {
	case res := <-done:
		return res.body, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Source) fetch(ctx context.Context) (body []byte, contentType string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.target, http.NoBody)
	if err != nil {
		return nil, "", fmt.Errorf("build scrape request: %w", err)
	}
	req.Header.Set("Accept", acceptHeader)
	req.Header.Set("User-Agent", s.userAgent)
	// The transport asks for gzip and decompresses transparently, so the
	// limit below counts decompressed bytes.
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("scrape: %w", quotedError{withoutURL(err)})
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Best effort: the status is the error, the excerpt only explains it.
		excerpt, _ := io.ReadAll(io.LimitReader(resp.Body, maxQuoteBytes))
		return nil, "", fmt.Errorf("scrape: HTTP status %d: %s", resp.StatusCode, strings.TrimSpace(sanitize(string(excerpt))))
	}
	body, err = readLimited(resp.Body, s.maxBody)
	if err != nil {
		return nil, "", err
	}
	return body, resp.Header.Get("Content-Type"), nil
}

// readLimited reads r whole but fails, rather than truncates, past limit
// bytes: a cut-off exposition would yield wrong counts.
func readLimited(r io.Reader, limit int64) ([]byte, error) {
	n := limit
	if n < math.MaxInt64 {
		n++ // one byte more tells "too large" from "exactly at the limit"
	}
	body, err := io.ReadAll(io.LimitReader(r, n))
	if err != nil {
		return nil, fmt.Errorf("read exposition: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("exposition exceeds the limit of %d bytes", limit)
	}
	return body, nil
}

// sniff tells OpenMetrics from the text format for bodies that arrive
// without a Content-Type: only OpenMetrics ends with a # EOF line. The
// OpenMetrics parser accepts nothing after that line, so trailing
// whitespace is cut from such a body.
func sniff(body []byte) (parseBody []byte, contentType string) {
	trimmed := bytes.TrimRight(body, " \t\r\n\v\f")
	if bytes.Equal(trimmed, []byte("# EOF")) || bytes.HasSuffix(trimmed, []byte("\n# EOF")) {
		return trimmed, openMetricsType
	}
	return body, textType
}

// withoutURL drops the *url.Error wrapper, whose message quotes the URL
// with any user name, query token or server-chosen redirect target.
func withoutURL(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return uerr.Err
	}
	return err
}

// sanitize makes untrusted text safe to embed in an error or warning: its
// first maxQuoteBytes bytes, as valid UTF-8, with every unprintable rune
// (control, format and bidi characters, line separators) as a space.
func sanitize(s string) string {
	if len(s) > maxQuoteBytes {
		s = s[:maxQuoteBytes]
	}
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

// quotedError bounds the message of an error that quotes untrusted input
// while keeping its cause reachable for errors.Is and errors.As.
type quotedError struct{ err error }

func (e quotedError) Error() string { return sanitize(e.err.Error()) }

func (e quotedError) Unwrap() error { return e.err }
