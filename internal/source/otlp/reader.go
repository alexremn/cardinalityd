package otlp

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// expected says what the input must be, for errors about input that is not.
const expected = `expected OTLP JSON, one {"resourceMetrics": [...]} object per line ` +
	`as the Collector's file exporter writes with format: json; ` +
	`binary protobuf (format: proto) and compressed files are not supported`

const chunkBytes = 64 << 10

// ctxReader reads the input on a goroutine of its own, one chunk per
// request, so that a Read returns once the context ends even while the read
// underneath blocks, as stdin from a pipe that stays open and silent does.
// That goroutine ends when the blocked read returns. Only it writes into
// buf, and only between a request and its answer.
type ctxReader struct {
	ctx      context.Context
	requests chan struct{}
	results  chan chunk
	done     chan struct{}
	buf      []byte
	unread   []byte
	err      error // what the input ended with
}

type chunk struct {
	n   int
	err error
}

func startReader(ctx context.Context, r io.Reader) *ctxReader {
	c := &ctxReader{
		ctx:      ctx,
		requests: make(chan struct{}),
		results:  make(chan chunk),
		done:     make(chan struct{}),
		buf:      make([]byte, chunkBytes),
	}
	go c.run(r)
	return c
}

func (c *ctxReader) run(r io.Reader) {
	for {
		select {
		case <-c.requests:
		case <-c.done:
			return
		}
		n, err := r.Read(c.buf)
		select {
		case c.results <- chunk{n, err}:
		case <-c.done:
			return
		}
		if err != nil {
			return
		}
	}
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if len(c.unread) == 0 {
		if c.err != nil {
			return 0, c.err
		}
		if err := c.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, c.unread)
	c.unread = c.unread[n:]
	return n, nil
}

// fill waits for the next chunk, or for the context to end.
func (c *ctxReader) fill() error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	select {
	case c.requests <- struct{}{}:
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
	select {
	case res := <-c.results:
		c.unread = c.buf[:res.n]
		switch {
		case errors.Is(res.err, io.EOF):
			// The scanner tells a cut-off document from the end of the input
			// only by io.EOF itself, not by an error that wraps it.
			c.err = io.EOF
		case res.err != nil:
			c.err = readError{res.err}
		}
		if res.n == 0 {
			return c.err
		}
		return nil
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
}

func (c *ctxReader) stop() { close(c.done) }

// readError marks a failure of the underlying reader, as opposed to input
// that is not OTLP JSON.
type readError struct{ err error }

func (e readError) Error() string { return e.err.Error() }
func (e readError) Unwrap() error { return e.err }

// describe says what was wrong with the input and what was expected,
// without repeating it. It recognises only errors of the reader and the
// scanner, whose types nothing else produces, so other errors, such as the
// sink's, pass unchanged.
func describe(err error) error {
	var (
		read   readError
		syntax syntaxError
	)
	switch {
	case errors.As(err, &read):
		return fmt.Errorf("read OTLP input: %w", read.err)
	case errors.As(err, &syntax):
		return fmt.Errorf("not OTLP JSON: invalid JSON at byte offset %d; %s", syntax.off, expected)
	}
	return err
}
