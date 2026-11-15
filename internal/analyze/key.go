package analyze

import (
	"fmt"
	"unicode/utf8"
	"unsafe"

	"github.com/cespare/xxhash/v2"

	"github.com/alexremn/cardinalityd/internal/source"
)

// MaxValueBytes is the longest label or owner value that is counted as it
// is. A longer value is counted under an abbreviation of at most 219 bytes:
// its first 200 bytes cut back to a rune boundary, "…", and the 16 hex digits
// of its xxhash64.
const MaxValueBytes = 256

const (
	abbrevPrefix = 200
	maxKeyBytes  = abbrevPrefix + len("…") + 16
	// maxNameBytes bounds metric and label names; Prometheus rejects longer
	// ones by default.
	maxNameBytes = source.MaxNameBytes
	hexDigits    = "0123456789abcdef"
)

// keyer abbreviates long values into a reused buffer, so counting a value
// never allocates unless it is new.
type keyer struct{ buf [maxKeyBytes]byte }

// key returns the counting key of v. An abbreviation aliases k's buffer and
// is valid only until the next call; like a string backed by a source buffer,
// every structure clones a key before keeping it.
func (k *keyer) key(v string) string {
	if len(v) <= MaxValueBytes {
		return v
	}
	return k.abbrev(v)
}

func (k *keyer) abbrev(v string) string {
	b := appendAbbrev(k.buf[:0], v)
	return unsafe.String(&b[0], len(b))
}

// abbreviate returns the counting key of v as a string the caller may keep.
func abbreviate(v string) string {
	if len(v) <= MaxValueBytes {
		return v
	}
	return string(appendAbbrev(make([]byte, 0, maxKeyBytes), v))
}

// appendAbbrev appends the abbreviation of a value longer than abbrevPrefix.
// ponytail: two long values with the same prefix and colliding 64-bit hashes
// share a key, and a short value can be crafted to equal a long value's key;
// either only merges counts. A longer digest would close that if it matters.
func appendAbbrev(dst []byte, v string) []byte {
	cut := abbrevPrefix
	for back := 0; back < utf8.UTFMax-1 && !utf8.RuneStart(v[cut]); back++ {
		cut--
	}
	dst = append(dst, v[:cut]...)
	dst = append(dst, "…"...)
	h := xxhash.Sum64String(v)
	for shift := 60; shift >= 0; shift -= 4 {
		dst = append(dst, hexDigits[h>>shift&0xf])
	}
	return dst
}

// metricNameError reports a metric name longer than maxNameBytes.
func metricNameError(name string) error {
	return fmt.Errorf("metric name %q… is %d bytes, longer than the %d allowed", name[:64], len(name), maxNameBytes)
}

// labelNameError reports a label name longer than maxNameBytes.
func labelNameError(metric, label string) error {
	return fmt.Errorf("metric %q: label name %q… is %d bytes, longer than the %d allowed", metric, label[:64], len(label), maxNameBytes)
}
