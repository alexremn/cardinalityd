package promapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitize(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "limit must not exceed 10000", "limit must not exceed 10000"},
		{"ascii controls", "a\x00b\nc\x1bd\x7f", "a b c d "},
		{"c1 and format controls", "a\u0085b\u202ec\u2028d", "a b c d"},
		{"invalid utf8", "a\xffb", "a�b"},
		{"cut at 300 bytes", strings.Repeat("x", 400), strings.Repeat("x", 300)},
		{"cut on a rune boundary", strings.Repeat("x", 299) + "é", strings.Repeat("x", 299)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sanitize(tt.in)
			if got != tt.want || !utf8.ValidString(got) {
				t.Errorf("sanitize(%q) = %q; want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestBoundedReader(t *testing.T) {
	tests := []struct {
		name          string
		body          string
		limit, window int64
		reset         bool
		wantErr       bool
	}{
		{"exactly the limit", "0123456789", 10, 10, false, false},
		{"one byte over the limit", "0123456789A", 10, 10, false, true},
		{"over the window", "0123456789", 100, 5, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newBoundedReader(strings.NewReader(tt.body), tt.limit, tt.window)

			// Act
			got, err := io.ReadAll(r)

			// Assert
			if tt.wantErr != errors.Is(err, errTooLarge) {
				t.Fatalf("ReadAll = %q, %v; want errTooLarge: %v", got, err, tt.wantErr)
			}
			if !tt.wantErr && string(got) != tt.body {
				t.Errorf("read %q; want %q", got, tt.body)
			}
		})
	}
}

func TestBoundedReader_ResetRestartsTheWindow(t *testing.T) {
	r := newBoundedReader(strings.NewReader("0123456789"), 100, 5)
	buf := make([]byte, 4)
	for range 3 {
		if _, err := io.ReadFull(r, buf[:3]); err != nil {
			t.Fatalf("read after reset: %v", err)
		}
		r.reset()
	}
}

func TestPathSegment(t *testing.T) {
	tests := map[string]string{
		"code":  "code",
		"a/b":   "a%2Fb",
		".":     "%2E",
		"..":    "%2E%2E",
		"...":   "...",
		"ü x?#": "%C3%BC%20x%3F%23",
	}
	for in, want := range tests {
		if got := pathSegment(in); got != want {
			t.Errorf("pathSegment(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestMetricSelector_RoundTrips(t *testing.T) {
	for _, name := range []string{"up", `a"b\c`, "métrique_ü", "a\nb", "a}b"} {
		sel := metricSelector(name)
		if got := metricOf(sel); got != name {
			t.Errorf("metricSelector(%q) = %s parses back as %q", name, sel, got)
		}
	}
}

func TestDo_StatusErrors(t *testing.T) {
	hostile := strings.Repeat("\x1b[31m\x00evil\n", 1000)
	tests := []struct {
		name    string
		status  int
		body    string
		want    string
		notWant string
	}{
		{"prometheus bad_data", http.StatusBadRequest, promLimitError,
			"HTTP 400: bad_data: limit must not exceed 10000", ""},
		{"plain text 404", http.StatusNotFound, promNotFound, "HTTP 404 Not Found", "page not found"},
		{"victoriametrics 422", http.StatusUnprocessableEntity, vmSeriesTooMany,
			"HTTP 422: 422: cannot fetch time series", ""},
		{"json without error fields", http.StatusBadGateway, `{"status":"error"}`, "HTTP 502 Bad Gateway", ""},
		{"error without type", http.StatusInternalServerError, `{"error":"boom"}`, "HTTP 500: boom", ""},
		{"hostile error text", http.StatusInternalServerError,
			`{"errorType":"x","error":` + jsonString(hostile) + `}`, "HTTP 500: x:", "\x1b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFake(t, "", func(w http.ResponseWriter, _ *http.Request, _ *request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			})
			s := newTestSource(t, f.URL, nil)

			// Act
			resp, err := s.client.do(context.Background(), http.MethodGet, s.client.endpoint(nil, "api", "v1", "x"), nil)

			// Assert
			if resp != nil {
				_ = resp.Body.Close()
				t.Fatal("non-200 must not return a response")
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v; want it to contain %q", err, tt.want)
			}
			if tt.notWant != "" && strings.Contains(err.Error(), tt.notWant) {
				t.Errorf("err = %q; must not contain %q", err, tt.notWant)
			}
			if len(err.Error()) > 2*maxServerText+100 {
				t.Errorf("error is %d bytes; server text must be cut", len(err.Error()))
			}
		})
	}
}

func TestGetJSON_Errors(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"undecodable", `{"status":`, "decode"},
		{"api error", `{"status":"error","errorType":"bad_data","error":"nope"}`, "bad_data: nope"},
		{"status missing", `{"data":{}}`, `status ""`},
		{"api error with mistyped data", `{"status":"error","errorType":"bad_data","error":"nope","data":"msg"}`, "bad_data: nope"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, "", replay(map[string]reply{"buildinfo": ok(tt.body)}))
			s := newTestSource(t, f.URL, nil)

			_, err := getJSON[buildInfo](context.Background(), s.client,
				s.client.endpoint(nil, "api", "v1", "status", "buildinfo"), bodyLimit(0))

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v; want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestDo_TransportAndRequestErrors(t *testing.T) {
	s := newTestSource(t, "http://127.0.0.1:1", nil)
	tests := []struct {
		name, method, target string
		form                 url.Values
	}{
		{"connection refused", http.MethodGet, "http://127.0.0.1:1/x", nil},
		{"invalid method", "BAD METHOD", "http://x/", url.Values{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := s.client.do(context.Background(), tt.method, tt.target, tt.form)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func jsonString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}
