package otlp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
)

// expected says what the input must be, for errors about input that is not.
const expected = `expected OTLP JSON, one {"resourceMetrics": [...]} object per line ` +
	`as the Collector's file exporter writes with format: json; ` +
	`binary protobuf (format: proto) and compressed files are not supported`

// errDocumentTooLarge is returned instead of a read that would take one
// document past its limit.
var errDocumentTooLarge = errors.New("document too large")

// docReader decodes one document per request on a goroutine of its own. A
// read that blocks, such as stdin from a pipe that stays open and silent,
// then holds that goroutine only: next returns when the context ends, and
// the goroutine exits once the read returns.
type docReader struct {
	requests chan struct{}
	results  chan decoded
	done     chan struct{}
}

type decoded struct {
	doc document
	// start is the byte offset of the document in the input.
	start int64
	err   error
}

// ponytail: a document is decoded whole, so memory peaks at about four
// times its size (237 MiB measured for a 63 MiB document, memory_test.go);
// the limit is the ceiling. Decoding token by token (json.Decoder.Token)
// would bound memory by one data point and lift the limit.
func startReader(r io.Reader, limit int64) *docReader {
	d := &docReader{requests: make(chan struct{}), results: make(chan decoded), done: make(chan struct{})}
	lr := &limitedReader{r: r, limit: limit}
	go d.run(json.NewDecoder(lr), lr)
	return d
}

func (d *docReader) run(dec *json.Decoder, lr *limitedReader) {
	for {
		select {
		case <-d.requests:
		case <-d.done:
			return
		}
		res := decoded{start: dec.InputOffset()}
		lr.startDocument(res.start)
		res.err = dec.Decode(&res.doc)
		select {
		case d.results <- res:
		case <-d.done:
			return
		}
		if res.err != nil {
			return
		}
	}
}

// next returns the next document, or io.EOF after the last one.
func (d *docReader) next(ctx context.Context) (decoded, error) {
	if err := ctx.Err(); err != nil {
		return decoded{}, err
	}
	select {
	case d.requests <- struct{}{}:
	case <-ctx.Done():
		return decoded{}, ctx.Err()
	}
	select {
	case res := <-d.results:
		return res, res.err
	case <-ctx.Done():
		return decoded{}, ctx.Err()
	}
}

func (d *docReader) stop() { close(d.done) }

// limitedReader fails, rather than truncates, a read that would take the
// current document past limit bytes. The decoder reads ahead, so the bytes
// it holds beyond the previous document count toward the next one.
type limitedReader struct {
	r     io.Reader
	limit int64
	read  int64 // bytes read from r
	end   int64 // offset that reads may not pass
}

func (l *limitedReader) startDocument(offset int64) { l.end = offset + l.limit }

func (l *limitedReader) Read(p []byte) (int, error) {
	room := l.end - l.read
	if room <= 0 {
		return 0, errDocumentTooLarge
	}
	if int64(len(p)) > room {
		p = p[:room]
	}
	n, err := l.r.Read(p)
	l.read += int64(n)
	switch {
	case errors.Is(err, io.EOF):
		// The decoder tells a cut-off document from the end of the input only
		// for io.EOF itself, not for an error that wraps it.
		err = io.EOF
	case err != nil:
		err = readError{err}
	}
	return n, err
}

// readError marks a failure of the underlying reader, as opposed to input
// the decoder refused.
type readError struct{ err error }

func (e readError) Error() string { return e.err.Error() }
func (e readError) Unwrap() error { return e.err }

// describe turns a decoding error into one that says what was wrong and
// what was expected, without repeating the input.
func describe(err error, limit int64) error {
	var (
		read   readError
		format formatError
		syntax *json.SyntaxError
		typ    *json.UnmarshalTypeError
	)
	switch {
	case errors.Is(err, errDocumentTooLarge):
		return fmt.Errorf("it exceeds the limit of %d MiB for one document", limit>>20)
	case errors.As(err, &read):
		return fmt.Errorf("read OTLP input: %w", read.err)
	case errors.As(err, &format):
		return format
	case errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("the input ends inside the document; a file the Collector is still writing can end in a partial line")
	case errors.As(err, &syntax):
		return fmt.Errorf("not OTLP JSON: invalid JSON at byte offset %d; %s", max(syntax.Offset-1, 0), expected)
	case errors.As(err, &typ):
		field := "the document"
		if typ.Field != "" {
			field = "field " + typ.Field
		}
		// Value can carry the number it found; only its kind is shown.
		found, _, _ := strings.Cut(typ.Value, " ")
		return fmt.Errorf("%s: expected %s, found %s", field, kind(typ.Type), article(found))
	}
	return fmt.Errorf("not OTLP JSON; %s", expected)
}

// kind names what OTLP JSON has where a value of type t is decoded.
func kind(t reflect.Type) string {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil {
		return "a JSON value"
	}
	switch t.Kind() {
	case reflect.Slice:
		return "an array"
	case reflect.Struct:
		return "an object"
	case reflect.Bool:
		return "true or false"
	case reflect.String:
		return "a string"
	}
	return "a JSON value"
}

func article(jsonKind string) string {
	switch jsonKind {
	case "array", "object":
		return "an " + jsonKind
	case "":
		return "something else"
	}
	return "a " + jsonKind
}
