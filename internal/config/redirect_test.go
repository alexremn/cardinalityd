package config

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestNewHTTPClient_FollowsSameHostRedirectWithCredentials(t *testing.T) {
	// Arrange
	rec := &recorder{}
	srv := newServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/next", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	c := mustClient(t, HTTP{BearerToken: "tok"})

	// Act
	err := get(t, c, srv.URL+"/start")

	// Assert
	if err != nil {
		t.Fatalf("GET error = %v", err)
	}
	got := rec.all()
	if len(got) != 2 || got[1].path != "/next" {
		t.Fatalf("server saw %+v, want /start then /next", got)
	}
	for _, s := range got {
		if a := s.header.Get("Authorization"); a != "Bearer tok" {
			t.Errorf("%s: Authorization = %q, want Bearer tok", s.path, a)
		}
	}
}

// redirectError returns the client's own error text, without the URL that
// net/http wraps around it.
func redirectError(t *testing.T, err error) string {
	t.Helper()
	var ue *url.Error
	if !errors.As(err, &ue) {
		t.Fatalf("error %v is not a *url.Error", err)
	}
	return ue.Err.Error()
}

func TestNewHTTPClient_RefusesCrossHostRedirect(t *testing.T) {
	// Arrange
	other := &recorder{}
	target := newServer(t, false, respond(other))
	origin := newServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/collect?k=v", http.StatusFound)
	})
	c := mustClient(t, HTTP{BearerToken: "zz-token-zz", Headers: []Header{{"X-Key", "zz-key-zz"}}})

	// Act
	err := get(t, c, origin.URL+"/start")

	// Assert
	if err == nil {
		t.Fatal("GET succeeded, want the redirect refused")
	}
	if got := other.all(); len(got) != 0 {
		t.Errorf("second server received %d requests, first with headers %v", len(got), got[0].header)
	}
	msg := redirectError(t, err)
	originURL, _ := url.Parse(origin.URL)
	targetURL, _ := url.Parse(target.URL)
	for _, w := range []string{originURL.Host, targetURL.Host} {
		if !strings.Contains(msg, w) {
			t.Errorf("error %q does not name host %q", msg, w)
		}
	}
	for _, leak := range []string{"/collect", "k=v", "zz-token-zz", "zz-key-zz"} {
		if strings.Contains(msg, leak) {
			t.Errorf("error %q contains %q", msg, leak)
		}
	}
}

func TestNewHTTPClient_RefusesHTTPSToHTTPDowngrade(t *testing.T) {
	// Arrange
	plainRec := &recorder{}
	plain := newServer(t, false, respond(plainRec))
	secure := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/", http.StatusFound)
	})
	c := mustClient(t, HTTP{BearerToken: "tok", InsecureSkipVerify: true})

	// Act
	err := get(t, c, secure.URL+"/")

	// Assert
	if err == nil {
		t.Fatal("GET succeeded, want the downgrade refused")
	}
	if got := plainRec.all(); len(got) != 0 {
		t.Errorf("plain server received %d requests", len(got))
	}
}

func TestSameOrigin(t *testing.T) {
	req := func(raw string) *http.Request {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Request{URL: u}
	}
	first := req("https://h.example:8443/a")
	tests := []struct {
		name   string
		next   string
		wantOK bool
	}{
		{"same origin other path", "https://h.example:8443/b?q=1", true},
		{"scheme downgrade on same host and port", "http://h.example:8443/a", false},
		{"other port", "https://h.example:9443/a", false},
		{"other host", "https://evil.example:8443/a", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := sameOrigin(req(tt.next), []*http.Request{first})

			if (err == nil) != tt.wantOK {
				t.Errorf("sameOrigin(%s) error = %v, want ok=%v", tt.next, err, tt.wantOK)
			}
		})
	}
}

func TestSameOrigin_QuotesHostileHost(t *testing.T) {
	// Arrange: a redirect target whose host carries a bidi override.
	first := &http.Request{URL: &url.URL{Scheme: "https", Host: "h.example"}}
	hostile := "evil" + string(rune(0x202E)) + ".example"
	next := &http.Request{URL: &url.URL{Scheme: "https", Host: hostile}}

	// Act
	err := sameOrigin(next, []*http.Request{first})

	// Assert
	if err == nil {
		t.Fatal("sameOrigin() = nil, want refusal")
	}
	if strings.Contains(err.Error(), hostile) {
		t.Errorf("error %q carries the raw host", err)
	}
	if !strings.Contains(err.Error(), `"https://h.example"`) {
		t.Errorf("error %q does not quote the original host", err)
	}
}

func TestNewHTTPClient_StopsRedirectLoop(t *testing.T) {
	// Arrange
	rec := &recorder{}
	srv := newServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	c := mustClient(t, HTTP{})

	// Act
	err := get(t, c, srv.URL+"/loop")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "stopped after 5 redirects") {
		t.Fatalf("GET error = %v, want redirect limit", err)
	}
	// The first request and five redirects; the sixth redirect is refused.
	if got := len(rec.all()); got != maxRedirects+1 {
		t.Errorf("server saw %d requests, want %d", got, maxRedirects+1)
	}
}

func TestNewHTTPClient_FollowsFiveRedirects(t *testing.T) {
	// Arrange: /r0 → /r1 → … → /r5, which answers.
	rec := &recorder{}
	srv := newServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		var n int
		if _, err := fmt.Sscanf(r.URL.Path, "/r%d", &n); err == nil && n < maxRedirects {
			http.Redirect(w, r, fmt.Sprintf("/r%d", n+1), http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	c := mustClient(t, HTTP{})

	// Act
	err := get(t, c, srv.URL+"/r0")

	// Assert
	if err != nil || len(rec.all()) != maxRedirects+1 {
		t.Fatalf("GET = %v after %d requests; want success after %d", err, len(rec.all()), maxRedirects+1)
	}
}
