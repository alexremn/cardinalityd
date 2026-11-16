package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

const fffd = "\uFFFD"

func TestSanitize(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"plain ASCII with spaces", "hello world", "hello world"},
		{"CSI colour sequence", "\x1b[31mred\x1b[0m", fffd + "[31mred" + fffd + "[0m"},
		{"OSC 8 hyperlink", "\x1b]8;;http://evil/\x07click\x1b]8;;\x07", fffd + "]8;;http://evil/" + fffd + "click" + fffd + "]8;;" + fffd},
		{"carriage return", "ok\rfake", "ok" + fffd + "fake"},
		{"line feed", "a\nb", "a" + fffd + "b"},
		{"tab", "a\tb", "a" + fffd + "b"},
		{"NUL", "a\x00b", "a" + fffd + "b"},
		{"DEL", "a\x7fb", "a" + fffd + "b"},
		{"C1 CSI", "a\u009b2Jb", "a" + fffd + "2Jb"},
		{"bidi override", "abc\u202Etxt.exe", "abc" + fffd + "txt.exe"},
		{"bidi isolate", "a\u2066b\u2069", "a" + fffd + "b" + fffd},
		{"zero-width joiner", "a\u200Db", "a" + fffd + "b"},
		{"byte order mark", "\uFEFFa", fffd + "a"},
		{"line separator", "a\u2028b", "a" + fffd + "b"},
		{"invalid byte", "a\xffb", "a" + fffd + "b"},
		{"truncated sequence", "a\xe2\x82b", "a" + fffd + fffd + "b"},
		{"emoji kept", "ok 🎉", "ok 🎉"},
		{"CJK kept", "日本語のテキスト", "日本語のテキスト"},
		{"combining mark kept", "e\u0301", "e\u0301"},
		{"valid replacement character kept", fffd, fffd},
		{"legacy workflow command", "##[error]x", fffd + "#[error]x"},
		{"legacy workflow command inside", "a ##[add-mask]s", "a " + fffd + "#[add-mask]s"},
		{"three hashes", "###[x]", "#" + fffd + "#[x]"},
		{"two legacy commands", "##[a]##[b]", fffd + "#[a]" + fffd + "#[b]"},
		{"workflow command", "::error::x", fffd + ":error::x"},
		{"workflow command after spaces", "  ::error::x", "  " + fffd + ":error::x"},
		{"workflow command after a tab", "\t::error::x", fffd + "::error::x"},
		{"double colon inside kept", "a::b", "a::b"},
		{"one colon kept", ":x", ":x"},
		{"hash bracket kept", "#[x] #x", "#[x] #x"},
		{"both commands", "::warning::##[add-mask]s", fffd + ":warning::" + fffd + "#[add-mask]s"},
		{"command behind a control character", "\x1b##[x", fffd + fffd + "#[x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Sanitize(tt.in)
			if got != tt.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if again := Sanitize(got); again != got {
				t.Errorf("Sanitize is not idempotent: %q, then %q", got, again)
			}
		})
	}
}

func TestSanitize_CleanInputDoesNotAllocate(t *testing.T) {
	clean := "a perfectly normal value 日本語 🎉"
	var out string

	allocs := testing.AllocsPerRun(100, func() { out = Sanitize(clean) })

	if allocs != 0 {
		t.Errorf("Sanitize allocated %v times on clean input", allocs)
	}
	if out != clean {
		t.Errorf("Sanitize changed clean input to %q", out)
	}
}

func TestTruncate(t *testing.T) {
	tests := []struct {
		in       string
		maxRunes int
		want     string
	}{
		{"hello", 10, "hello"},
		{"hello", 5, "hello"},
		{"hello", 4, "hel…"},
		{"hello", 2, "h…"},
		{"hello", 1, "…"},
		{"h", 1, "h"},
		{"hello", 0, ""},
		{"hello", -3, ""},
		{"", 3, ""},
		{"日本語テキスト", 4, "日本語…"},
		{"日本語", 3, "日本語"},
		{"🎉🎉🎉", 2, "🎉…"},
		{"héllo", 3, "hé…"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got := Truncate(tt.in, tt.maxRunes)

			if got != tt.want {
				t.Errorf("Truncate(%q, %d) = %q, want %q", tt.in, tt.maxRunes, got, tt.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("Truncate(%q, %d) split a rune: %q", tt.in, tt.maxRunes, got)
			}
		})
	}
}

func TestCount(t *testing.T) {
	tests := []struct {
		in   uint64
		want string
	}{
		{0, "0"},
		{7, "7"},
		{999, "999"},
		{1000, "1,000"},
		{12345, "12,345"},
		{999999, "999,999"},
		{1234567, "1,234,567"},
		{math.MaxUint64, "18,446,744,073,709,551,615"},
	}
	for _, tt := range tests {
		if got := Count(tt.in); got != tt.want {
			t.Errorf("Count(%d) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestUSD(t *testing.T) {
	tests := []struct {
		in   float64
		want string
	}{
		{0, "$0.00"},
		{math.Copysign(0, -1), "$0.00"},
		{0.004, "<$0.01"},
		{0.005, "<$0.01"},
		{0.0099, "<$0.01"},
		{0.01, "$0.01"},
		{0.994, "$0.99"},
		{999.995, "$1,000.00"},
		{1234.5, "$1,234.50"},
		{1e9, "$1,000,000,000.00"},
		{math.NaN(), "n/a"},
		{math.Inf(1), "n/a"},
		{math.Inf(-1), "n/a"},
		{-1, "n/a"},
		{-0.001, "n/a"},
	}
	for _, tt := range tests {
		if got := USD(tt.in); got != tt.want {
			t.Errorf("USD(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestPercent(t *testing.T) {
	tests := []struct {
		in   float64
		want string
	}{
		{0.1234, "12.3%"},
		{0, "0.0%"},
		{math.Copysign(0, -1), "0.0%"},
		{-0.0004, "0.0%"},
		{1e307, "n/a"},
		{1, "100.0%"},
		{0.5, "50.0%"},
		{0.0004, "0.0%"},
		{2.5, "250.0%"},
		{math.NaN(), "n/a"},
		{math.Inf(1), "n/a"},
		{math.Inf(-1), "n/a"},
	}
	for _, tt := range tests {
		if got := Percent(tt.in); got != tt.want {
			t.Errorf("Percent(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestWriteJSON(t *testing.T) {
	// Arrange
	v := struct {
		Name string `json:"name"`
		List []int  `json:"list"`
	}{Name: "<a> & <b>", List: []int{1, 2}}
	want := "{\n  \"name\": \"<a> & <b>\",\n  \"list\": [\n    1,\n    2\n  ]\n}\n"
	var buf bytes.Buffer

	// Act
	err := WriteJSON(&buf, v)

	// Assert
	if err != nil {
		t.Fatalf("WriteJSON() error = %v", err)
	}
	if buf.String() != want {
		t.Errorf("WriteJSON() wrote %q, want %q", buf.String(), want)
	}
}

func TestWriteJSON_Errors(t *testing.T) {
	boom := errors.New("boom")
	if err := WriteJSON(&bytes.Buffer{}, make(chan int)); err == nil {
		t.Error("WriteJSON(chan) = nil, want error")
	}
	if err := WriteJSON(failingWriter{boom}, map[string]int{"a": 1}); !errors.Is(err, boom) {
		t.Errorf("WriteJSON(failing writer) = %v, want %v", err, boom)
	}
}

func FuzzSanitize(f *testing.F) {
	for _, s := range []string{"", "plain", "\x1b[31m", "a\u202Eb", "\xff\xfe", "日本語", "🎉\u200D🎉", "\r\n\t"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got := Sanitize(in)
		if !utf8.ValidString(got) {
			t.Fatalf("Sanitize(%q) = %q is not valid UTF-8", in, got)
		}
		if i := strings.IndexFunc(got, func(r rune) bool { return !unicode.IsPrint(r) }); i >= 0 {
			t.Fatalf("Sanitize(%q) = %q keeps a non-printable rune at byte %d", in, got, i)
		}
		if strings.Contains(got, "##[") || strings.HasPrefix(strings.TrimLeft(got, " "), "::") {
			t.Fatalf("Sanitize(%q) = %q is a workflow command", in, got)
		}
		if again := Sanitize(got); again != got {
			t.Fatalf("Sanitize(%q) = %q, then %q: not idempotent", in, got, again)
		}
		clean := utf8.ValidString(in) && strings.IndexFunc(in, func(r rune) bool { return !unicode.IsPrint(r) }) < 0 &&
			!strings.Contains(in, "##[") && !strings.HasPrefix(strings.TrimLeft(in, " "), "::")
		if clean && got != in {
			t.Fatalf("Sanitize(%q) = %q changed clean input", in, got)
		}
		if utf8.RuneCountInString(got) != utf8.RuneCountInString(in) {
			t.Fatalf("Sanitize(%q) = %q changed the rune count", in, got)
		}
	})
}

func TestWriteJSON_EscapesWhatATerminalWouldInterpret(t *testing.T) {
	// Arrange: C1 CSI, a bidi override, a zero-width space, a tag character
	// outside the BMP, next to text that must stay readable.
	in := map[string]string{"v": "a\u009b2Jb\u202ec\u200bd\U000e0001e\x7f-ok-\u00e9\u4e16\U0001f600"}
	var buf bytes.Buffer

	// Act
	if err := WriteJSON(&buf, in); err != nil {
		t.Fatal(err)
	}

	// Assert
	out := buf.String()
	for _, r := range out {
		if r != '\n' && !unicode.IsPrint(r) {
			t.Errorf("output contains raw %U: %q", r, out)
		}
	}
	for _, want := range []string{`\u009b`, `\u202e`, `\u200b`, `\udb40\udc01`, `\u007f`, "-ok-\u00e9\u4e16\U0001f600"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q: %s", want, out)
		}
	}
	var back map[string]string
	if err := json.Unmarshal(buf.Bytes(), &back); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	if back["v"] != in["v"] {
		t.Errorf("round trip changed the value: %q", back["v"])
	}
}

func TestWriteJSON_EscapesLegacyWorkflowCommands(t *testing.T) {
	// Arrange
	in := map[string]string{"##[error]x": "a ###[add-mask]s ##[", "::error::x": "::warning::y"}
	var buf bytes.Buffer

	// Act
	if err := WriteJSON(&buf, in); err != nil {
		t.Fatal(err)
	}

	// Assert
	if strings.Contains(buf.String(), "##[") {
		t.Errorf("raw ##[ in %s", buf.String())
	}
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " "), "::") {
			t.Errorf("line %q starts with ::", line)
		}
	}
	var back map[string]string
	if err := json.Unmarshal(buf.Bytes(), &back); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	if !reflect.DeepEqual(back, in) {
		t.Errorf("round trip gave %q, want %q", back, in)
	}
}

func TestWriteJSON_LeavesCleanOutputUntouched(t *testing.T) {
	doc := []byte("{\n  \"a\": \"plain \u00e9\"\n}\n")

	if got := escapeUnprintable(doc); &got[0] != &doc[0] {
		t.Error("clean output was copied")
	}
}

func FuzzWriteJSON(f *testing.F) {
	for _, seed := range []string{"", "plain", "\u009b[2J", "\u202e", "\xff\xfe", "\U000e0001", "a\nb\tc\x00"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		var buf bytes.Buffer
		if err := WriteJSON(&buf, []string{s}); err != nil {
			t.Fatal(err)
		}
		for _, r := range buf.String() {
			if r != '\n' && !unicode.IsPrint(r) {
				t.Fatalf("raw %U in output for %q", r, s)
			}
		}
		if strings.Contains(buf.String(), "##[") {
			t.Fatalf("raw ##[ in output for %q", s)
		}
		var back []string
		if err := json.Unmarshal(buf.Bytes(), &back); err != nil {
			t.Fatalf("not JSON for %q: %v", s, err)
		}
		// The encoder replaces each invalid byte with U+FFFD, as []rune does.
		if want := string([]rune(s)); len(back) != 1 || back[0] != want {
			t.Fatalf("round trip of %q gave %q, want %q", s, back, want)
		}
	})
}

func TestPlural(t *testing.T) {
	tests := []struct {
		n    uint64
		want string
	}{{0, "0 metrics"}, {1, "1 metric"}, {2, "2 metrics"}, {1234, "1,234 metrics"}}
	for _, tt := range tests {
		if got := Plural(tt.n, "metric"); got != tt.want {
			t.Errorf("Plural(%d) = %q, want %q", tt.n, got, tt.want)
		}
	}
}
