package scrape

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStream_HTTPContextCancelledBeforeRequest(t *testing.T) {
	// Arrange
	hits := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits <- struct{}{} }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	_, _, err := streamWith(ctx, t, mustNew(t, Options{Target: srv.URL}), &recorder{})

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(hits) != 0 {
		t.Error("request was sent despite a cancelled context")
	}
}

// cancelAfterHeaders cancels the scrape's context as soon as the response
// headers are in, so cancellation is certain to hit the body read.
type cancelAfterHeaders struct {
	next   http.RoundTripper
	cancel context.CancelFunc
}

func (c cancelAfterHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.next.RoundTrip(r)
	c.cancel()
	return resp, err
}

func TestStream_HTTPContextCancelledDuringBody(t *testing.T) {
	// Arrange
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", textCT)
		io.WriteString(w, "a 1\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &http.Client{Transport: cancelAfterHeaders{next: srv.Client().Transport, cancel: cancel}}

	// Act
	got, _, err := streamWith(ctx, t, mustNew(t, Options{Target: srv.URL, HTTPClient: client}), &recorder{})

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(got) != 0 {
		t.Errorf("delivered %q from a cut-off body", got)
	}
}

func TestStream_HTTPSlowServerHonoursDeadline(t *testing.T) {
	// Arrange
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()

	// Act
	_, _, err := streamWith(ctx, t, mustNew(t, Options{Target: srv.URL}), &recorder{})

	// Assert
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("returned after %v", elapsed)
	}
}

func TestStream_HTTPConnectionErrorHidesCredentials(t *testing.T) {
	// Arrange: an address nothing listens on, and a server that redirects
	// there through a long URL carrying a token.
	closed := httptest.NewServer(http.NotFoundHandler())
	addr := closed.Listener.Addr().String()
	closed.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+addr+"/"+strings.Repeat("p", 5000)+"?token=t0ken", http.StatusFound)
	}))
	defer redirect.Close()
	tests := []struct {
		name, target string
	}{
		{"user info and query", "http://alice:s3cret@" + addr + "/metrics?token=t0ken"},
		{"redirect target", redirect.URL},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, _, err := scrapeURL(t, Options{Target: tt.target})

			// Assert
			if err == nil {
				t.Fatal("want a connection error")
			}
			msg := err.Error()
			for _, secret := range []string{"alice", "s3cret", "t0ken"} {
				if strings.Contains(msg, secret) {
					t.Errorf("error leaks %q: %s", secret, msg)
				}
			}
			if len(msg) > len("scrape: ")+maxQuoteBytes {
				t.Errorf("error is %d bytes", len(msg))
			}
		})
	}
}
