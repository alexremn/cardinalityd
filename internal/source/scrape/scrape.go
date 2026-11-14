// Package scrape reads one Prometheus or OpenMetrics exposition from an HTTP
// endpoint, a file or stdin and delivers its series as Prometheus would
// ingest them, using Prometheus' own exposition parser.
//
// An exposition does not guarantee that a metric's series are contiguous, so
// the source never signals the end of a metric.
package scrape

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/alexremn/cardinalityd/internal/source"
)

// DefaultMaxBodyBytes caps an exposition when Options.MaxBodyBytes is zero.
const DefaultMaxBodyBytes int64 = 256 << 20 // 256 MiB

const (
	stdinTarget      = "-"
	defaultTimeout   = 30 * time.Second
	defaultUserAgent = "cardinalityd"
)

// Options configures a Source.
type Options struct {
	// Target is an http:// or https:// URL, a file path, or "-" for Stdin.
	Target string
	// HTTPClient performs URL scrapes. nil means a client with a 30s timeout.
	HTTPClient *http.Client
	// Stdin is read when Target is "-".
	Stdin io.Reader
	// MaxBodyBytes caps the exposition size. Zero means DefaultMaxBodyBytes.
	MaxBodyBytes int64
	// UserAgent for URL scrapes. Empty means "cardinalityd".
	UserAgent string
}

// Source streams the series of one exposition.
type Source struct {
	target    string
	isURL     bool
	client    *http.Client
	stdin     io.Reader
	maxBody   int64
	userAgent string
}

var _ source.Source = (*Source)(nil)

// New validates opts and returns a Source. It does no I/O, so a missing file
// or an unreachable endpoint only fails Stream.
func New(opts Options) (*Source, error) {
	s := &Source{
		target:    opts.Target,
		isURL:     strings.Contains(opts.Target, "://"),
		client:    opts.HTTPClient,
		stdin:     opts.Stdin,
		maxBody:   opts.MaxBodyBytes,
		userAgent: opts.UserAgent,
	}
	switch {
	case s.target == "":
		return nil, errors.New("scrape target is empty")
	case s.isURL:
		if err := validateURL(s.target); err != nil {
			return nil, err
		}
	case s.target == stdinTarget && s.stdin == nil:
		return nil, errors.New("scrape target - needs a stdin reader")
	}
	if s.maxBody < 0 {
		return nil, fmt.Errorf("max body bytes %d is negative", s.maxBody)
	}
	if s.maxBody == 0 {
		s.maxBody = DefaultMaxBodyBytes
	}
	if s.client == nil {
		s.client = &http.Client{Timeout: defaultTimeout}
	}
	if s.userAgent == "" {
		s.userAgent = defaultUserAgent
	}
	return s, nil
}

// validateURL accepts only http and https URLs that name a host. Errors
// never repeat the URL, which may carry credentials.
func validateURL(target string) error {
	u, err := url.Parse(target)
	if err != nil {
		return fmt.Errorf("scrape target is not a valid URL: %w", withoutURL(err))
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("scrape target scheme %q is not http or https", u.Scheme)
	}
	if u.Hostname() == "" {
		return errors.New("scrape target URL has no host")
	}
	return nil
}

// Stream reads the whole exposition, then parses it and delivers every
// series to sink. Stats.TotalSeries counts the series delivered. A stdin
// source can be streamed only once: the reader is consumed, and after a
// cancelled Stream a read from it may still be in flight.
func (s *Source) Stream(ctx context.Context, sink source.Sink) (source.Stats, error) {
	if err := ctx.Err(); err != nil {
		return source.Stats{}, err
	}
	body, contentType, err := s.read(ctx)
	if err != nil {
		return source.Stats{}, err
	}
	return parse(ctx, body, contentType, sink)
}
