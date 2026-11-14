package scrape

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/alexremn/cardinalityd/internal/source"
)

const textCT = "text/plain; version=0.0.4; charset=utf-8"

// serve starts a server whose handler writes body with the given content
// type; a nil contentType suppresses the header altogether.
func serve(t *testing.T, contentType *string, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if contentType == nil {
			w.Header()["Content-Type"] = nil
		} else {
			w.Header().Set("Content-Type", *contentType)
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func ptr(s string) *string { return &s }

func scrapeURL(t *testing.T, opts Options) ([]string, source.Stats, error) {
	t.Helper()
	return streamWith(context.Background(), t, mustNew(t, opts), &recorder{})
}

func TestStream_HTTPTextFormat(t *testing.T) {
	// Arrange
	srv := serve(t, ptr(textCT), "# TYPE up gauge\nup{job=\"api\",instance=\"a:1\"} 1\n")

	// Act
	got, stats, err := streamWith(context.Background(), t, mustNew(t, Options{Target: srv.URL}), &recorder{})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{`up{instance="a:1",job="api"}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if stats.TotalSeries != 1 || len(stats.Warnings) != 0 {
		t.Errorf("stats = %+v", stats)
	}
}

func TestStream_HTTPOpenMetrics(t *testing.T) {
	// Arrange
	const body = "# TYPE http_requests counter\n" +
		"# HELP http_requests Requests handled.\n" +
		"http_requests_total{code=\"200\"} 10 # {trace_id=\"abc123\"} 1.0 1700000000.000\n" +
		"http_requests_created{code=\"200\"} 1700000000.0\n" +
		"# TYPE build info\n" +
		"build_info{version=\"1.2.3\"} 1\n" +
		"# TYPE feature stateset\n" +
		"feature{feature=\"a\"} 1\n" +
		"feature{feature=\"b\"} 0\n" +
		"# TYPE thing unknown\n" +
		"thing 3\n" +
		"# EOF\n"
	srv := serve(t, ptr("application/openmetrics-text; version=1.0.0; charset=utf-8"), body)

	// Act
	got, stats, err := streamWith(context.Background(), t, mustNew(t, Options{Target: srv.URL}), &recorder{})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`http_requests_total{code="200"}`, `http_requests_created{code="200"}`,
		`build_info{version="1.2.3"}`, `feature{feature="a"}`, `feature{feature="b"}`, `thing{}`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if len(stats.Warnings) != 0 {
		t.Errorf("warnings: %q", stats.Warnings)
	}
}

func TestStream_HTTPGzip(t *testing.T) {
	// Arrange
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			http.Error(w, "gzip required", http.StatusNotAcceptable)
			return
		}
		w.Header().Set("Content-Type", textCT)
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		io.WriteString(gz, "a{x=\"1\"} 1\nb 2\n")
		gz.Close()
	}))
	defer srv.Close()

	// Act
	got, _, err := streamWith(context.Background(), t, mustNew(t, Options{Target: srv.URL}), &recorder{})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{`a{x="1"}`, `b{}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestStream_HTTPLimitAppliesToDecompressedBytes(t *testing.T) {
	// Arrange: ~70 KB of exposition that compresses far below the limit.
	plain := strings.Repeat("# padding comment line\n", 3000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", textCT)
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		io.WriteString(gz, plain)
		gz.Close()
	}))
	defer srv.Close()

	// Act
	_, _, err := scrapeURL(t, Options{Target: srv.URL, MaxBodyBytes: 1024})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "1024") {
		t.Fatalf("err = %v, want the 1024-byte limit named", err)
	}
}

func TestStream_HTTPBodySizeLimit(t *testing.T) {
	tests := []struct {
		body    string
		wantErr bool
	}{
		{"a 1\n# " + strings.Repeat("p", 93) + "\n", false}, // exactly 100 bytes
		{"a 1\n# " + strings.Repeat("p", 94) + "\n", true},  // 101 bytes
	}
	for _, tt := range tests {
		// Arrange
		srv := serve(t, ptr(textCT), tt.body)

		// Act
		got, _, err := scrapeURL(t, Options{Target: srv.URL, MaxBodyBytes: 100})

		// Assert
		if (err != nil) != tt.wantErr {
			t.Fatalf("%d bytes: err = %v, wantErr %v", len(tt.body), err, tt.wantErr)
		}
		if tt.wantErr && (!strings.Contains(err.Error(), "100") || len(got) != 0) {
			t.Errorf("%d bytes: err = %v, delivered %q", len(tt.body), err, got)
		}
	}
}

func TestStream_HTTPMissingContentTypeFallsBackWithWarning(t *testing.T) {
	// Arrange
	srv := serve(t, nil, "a 1\n")

	// Act
	got, stats, err := scrapeURL(t, Options{Target: srv.URL})

	// Assert
	if err != nil || !reflect.DeepEqual(got, []string{`a{}`}) {
		t.Fatalf("got %q, %v", got, err)
	}
	if len(stats.Warnings) != 1 || !strings.Contains(stats.Warnings[0], "Content-Type") {
		t.Errorf("warnings = %q, want one about the Content-Type", stats.Warnings)
	}
}

func TestStream_HTTPFallbackWarningIsBounded(t *testing.T) {
	// Arrange
	srv := serve(t, ptr("application/x-"+strings.Repeat("a", 5000)), "a 1\n")

	// Act
	got, stats, err := scrapeURL(t, Options{Target: srv.URL})

	// Assert
	if err != nil || len(got) != 1 {
		t.Fatalf("got %q, %v", got, err)
	}
	if len(stats.Warnings) != 1 {
		t.Fatalf("warnings = %q, want one", stats.Warnings)
	}
	if n := len(stats.Warnings[0]); n > maxQuoteBytes {
		t.Errorf("warning is %d bytes, want at most %d", n, maxQuoteBytes)
	}
}

func TestStream_HTTPNon200QuotesBoundedSanitizedBody(t *testing.T) {
	// Arrange
	body := "overloaded\x00\x1b[31m\a\r\n" + strings.Repeat("x", 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, body)
	}))
	defer srv.Close()

	// Act
	got, _, err := scrapeURL(t, Options{Target: srv.URL})

	// Assert
	if err == nil {
		t.Fatal("want an error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "503") || !strings.Contains(msg, "overloaded") {
		t.Errorf("error lacks status or body: %q", msg)
	}
	if strings.ContainsFunc(msg, unicode.IsControl) {
		t.Errorf("error contains control characters: %q", msg)
	}
	if n := strings.Count(msg, "x"); n > maxQuoteBytes {
		t.Errorf("error quotes %d body bytes", n)
	}
	if len(got) != 0 {
		t.Errorf("delivered %q", got)
	}
}

func TestStream_HTTPRequestHeaders(t *testing.T) {
	const wantAccept = "application/openmetrics-text;version=1.0.0;escaping=allow-utf-8;q=0.7," +
		"application/openmetrics-text;version=0.0.1;q=0.6," +
		"text/plain;version=1.0.0;escaping=allow-utf-8;q=0.5," +
		"text/plain;version=0.0.4;q=0.4,*/*;q=0.3"
	tests := []struct {
		name, userAgent, wantUA string
	}{
		{"default user agent", "", "cardinalityd"},
		{"custom user agent", "probe/1.0", "probe/1.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			requests := make(chan *http.Request, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.Clone(context.Background())
				w.Header().Set("Content-Type", textCT)
				io.WriteString(w, "a 1\n")
			}))
			defer srv.Close()

			// Act
			_, _, err := scrapeURL(t, Options{Target: srv.URL + "/metrics", UserAgent: tt.userAgent, HTTPClient: srv.Client()})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			r := <-requests
			if r.Method != http.MethodGet || r.URL.Path != "/metrics" {
				t.Errorf("request %s %s", r.Method, r.URL.Path)
			}
			if got := r.Header.Get("Accept"); got != wantAccept {
				t.Errorf("Accept = %q\nwant      %q", got, wantAccept)
			}
			if got := r.Header.Get("User-Agent"); got != tt.wantUA {
				t.Errorf("User-Agent = %q, want %q", got, tt.wantUA)
			}
		})
	}
}
