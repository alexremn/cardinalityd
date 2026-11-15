package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
)

func newFlags(t *testing.T) *pflag.FlagSet {
	t.Helper()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	fs.String("name", "default", "")
	fs.Int("count", 1, "")
	fs.Int64("big", 0, "")
	fs.Bool("verbose", false, "")
	fs.Duration("timeout", time.Second, "")
	fs.StringArray("header", nil, "")
	fs.String("config", "", "")
	fs.Bool("version", false, "")
	return fs
}

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	return path
}

func mustGet[T any](t *testing.T, get func(string) (T, error), name string) T {
	t.Helper()
	v, err := get(name)
	if err != nil {
		t.Fatalf("get %q: %v", name, err)
	}
	return v
}

func TestApplyFile_SetsEveryFlagKind(t *testing.T) {
	// Arrange
	fs := newFlags(t)
	path := writeTemp(t, "name: from-file\ncount: 42\nbig: 1000000\nverbose: true\ntimeout: 30s\nheader: [\"X-A: 1\", \"X-B: 2\"]\n")

	// Act
	err := ApplyFile(path, fs)

	// Assert
	if err != nil {
		t.Fatalf("ApplyFile() error = %v", err)
	}
	if got := mustGet(t, fs.GetString, "name"); got != "from-file" {
		t.Errorf("name = %q", got)
	}
	if got := mustGet(t, fs.GetInt, "count"); got != 42 {
		t.Errorf("count = %d", got)
	}
	if got := mustGet(t, fs.GetInt64, "big"); got != 1_000_000 {
		t.Errorf("big = %d", got)
	}
	if got := mustGet(t, fs.GetBool, "verbose"); !got {
		t.Error("verbose = false")
	}
	if got := mustGet(t, fs.GetDuration, "timeout"); got != 30*time.Second {
		t.Errorf("timeout = %v", got)
	}
	if got := mustGet(t, fs.GetStringArray, "header"); !slices.Equal(got, []string{"X-A: 1", "X-B: 2"}) {
		t.Errorf("header = %q", got)
	}
}

func TestApplyFile_CommandLineWins(t *testing.T) {
	// Arrange
	fs := newFlags(t)
	if err := fs.Parse([]string{"--name=cli", "--header=X-C: 3"}); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	path := writeTemp(t, "name: from-file\ncount: 7\nheader: [\"X-A: 1\"]\n")

	// Act
	err := ApplyFile(path, fs)

	// Assert
	if err != nil {
		t.Fatalf("ApplyFile() error = %v", err)
	}
	if got := mustGet(t, fs.GetString, "name"); got != "cli" {
		t.Errorf("name = %q, want cli", got)
	}
	if got := mustGet(t, fs.GetStringArray, "header"); !slices.Equal(got, []string{"X-C: 3"}) {
		t.Errorf("header = %q, want only the command-line value", got)
	}
	if got := mustGet(t, fs.GetInt, "count"); got != 7 {
		t.Errorf("count = %d, want 7 from the file", got)
	}
}

func TestApplyFile_ScalarTextIsPreserved(t *testing.T) {
	tests := []struct {
		yaml string
		want string
	}{
		{"name: 1000000", "1000000"},
		{"name: 12345678901234567890", "12345678901234567890"},
		{"name: 1.50", "1.50"},
		{"name: 0x1F", "0x1F"},
		{"name: True", "true"},
		{"name: FALSE", "false"},
		{"name: yes", "yes"},
		{"name: 2026-01-02", "2026-01-02"},
		{"name: \"quoted: text\"", "quoted: text"},
	}
	for _, tt := range tests {
		t.Run(tt.yaml, func(t *testing.T) {
			fs := newFlags(t)

			err := ApplyFile(writeTemp(t, tt.yaml+"\n"), fs)

			if err != nil {
				t.Fatalf("ApplyFile() error = %v", err)
			}
			if got := mustGet(t, fs.GetString, "name"); got != tt.want {
				t.Errorf("name = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyFile_RejectsInvalidFiles(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want []string
	}{
		{"unknown key", "nope: 1\n", []string{`"nope"`, "unknown"}},
		{"nested mapping", "name: {a: 1}\n", []string{`"name"`, "scalar"}},
		{"null value", "name: ~\n", []string{`"name"`, "null"}},
		{"missing value", "name:\n", []string{`"name"`, "null"}},
		{"nested list", "header: [a, [b]]\n", []string{`"header"`, "scalar"}},
		{"empty list", "header: []\n", []string{`"header"`, "empty list"}},
		{"null list item", "header: [a, ~]\n", []string{`"header"`, "null"}},
		{"alias value", "name: &x v\ncount: *x\n", []string{`"count"`, "scalar"}},
		{"binary value", "name: !!binary aGk=\n", []string{`"name"`, "!!binary"}},
		{"refused key config", "config: other.yaml\n", []string{`"config"`}},
		{"refused key help", "help: true\n", []string{`"help"`}},
		{"refused key version", "version: true\n", []string{`"version"`}},
		{"value the flag rejects", "count: abc\n", []string{`"count"`}},
		{"duplicate key", "name: a\nname: b\n", []string{`"name"`, "more than once"}},
		{"non-scalar key", "[a]: b\n", []string{"key"}},
		{"top level is a list", "- a\n- b\n", []string{"mapping"}},
		{"top level is a scalar", "just text\n", []string{"mapping"}},
		{"multiple documents", "name: a\n---\nname: b\n", []string{"multiple"}},
		{"malformed second document", "name: a\n---\nname: [\n", []string{"after the first document"}},
		{"explicit bool tag on a non-bool", "verbose: !!bool yes\n", []string{`"verbose"`}},
		{"syntax error", "name: [\n", []string{"yaml"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			fs := newFlags(t)
			path := writeTemp(t, tt.yaml)

			// Act
			err := ApplyFile(path, fs)

			// Assert
			if err == nil {
				t.Fatalf("ApplyFile() = nil, want error containing %q", tt.want)
			}
			for _, w := range append(tt.want, path) {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
		})
	}
}

func TestApplyFile_ValidatesValuesOfFlagsSetOnCommandLine(t *testing.T) {
	fs := newFlags(t)
	if err := fs.Parse([]string{"--name=cli"}); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	err := ApplyFile(writeTemp(t, "name: {a: 1}\n"), fs)

	if err == nil {
		t.Error("ApplyFile() = nil, want error for a nested mapping")
	}
}

func TestApplyFile_NoSettings(t *testing.T) {
	tests := []struct {
		name string
		path func(t *testing.T) string
	}{
		{"empty path", func(*testing.T) string { return "" }},
		{"empty file", func(t *testing.T) string { return writeTemp(t, "") }},
		{"comments only", func(t *testing.T) string { return writeTemp(t, "# nothing here\n") }},
		{"empty mapping", func(t *testing.T) string { return writeTemp(t, "{}\n") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := newFlags(t)

			err := ApplyFile(tt.path(t), fs)

			if err != nil {
				t.Fatalf("ApplyFile() error = %v", err)
			}
			if got := mustGet(t, fs.GetString, "name"); got != "default" {
				t.Errorf("name = %q, want default", got)
			}
		})
	}
}

// strictValue is a flag value that rejects everything, like a validating
// credential flag would.
type strictValue struct{}

func (strictValue) String() string   { return "" }
func (strictValue) Set(string) error { return errors.New("value has the wrong form") }
func (strictValue) Type() string     { return "strict" }

func TestApplyFile_SetErrorDoesNotEchoValue(t *testing.T) {
	// Arrange
	const hidden = "zz-hidden-zz"
	fs := newFlags(t)
	fs.Var(strictValue{}, "secret-header", "")
	path := writeTemp(t, "secret-header: \"Authorization: Bearer "+hidden+"\"\n")

	// Act
	err := ApplyFile(path, fs)

	// Assert
	if err == nil {
		t.Fatal("ApplyFile() = nil, want the flag's error")
	}
	for _, w := range []string{`"secret-header"`, "wrong form", path} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q does not contain %q", err, w)
		}
	}
	if strings.Contains(err.Error(), hidden) {
		t.Errorf("error %q echoes the value", err)
	}
}

func FuzzApplyFile(f *testing.F) {
	for _, s := range []string{"name: a\ncount: 2\nheader: [a, b]\n", "- a\n", "name: {a: 1}\n", "name: &x v\ncount: *x\n", "[a]: b\n", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		_ = ApplyFile(writeTemp(t, src), newFlags(t))
	})
}

func TestApplyFile_FileErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	tooBig := writeTemp(t, "name: x\n#"+strings.Repeat("x", maxConfigBytes)+"\n")
	tests := []struct {
		name string
		path string
		want string
	}{
		{"missing file", missing, "missing.yaml"},
		{"oversize file", tooBig, "larger than"},
		{"directory", t.TempDir(), "config file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ApplyFile(tt.path, newFlags(t))

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ApplyFile() error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestApplyFile_SkipsKeysOfOtherCommands(t *testing.T) {
	// Arrange: one file shared by commands that take different flags.
	fs := newFlags(t)
	path := writeTemp(t, "name: shared\nlimit: 5\npricing: datadog\n")

	// Act
	err := ApplyFile(path, fs, "limit", "pricing")

	// Assert
	if err != nil || mustGet(t, fs.GetString, "name") != "shared" {
		t.Fatalf("ApplyFile() = %v; want the other commands' keys skipped", err)
	}
	if err := ApplyFile(writeTemp(t, "limt: 5\n"), fs, "limit"); err == nil || !strings.Contains(err.Error(), `unknown key "limt"`) {
		t.Errorf("a key no command takes: err = %v; want it refused", err)
	}
	if err := ApplyFile(writeTemp(t, "limit: 5\nlimit: 6\n"), fs, "limit"); err == nil || !strings.Contains(err.Error(), "more than once") {
		t.Errorf("a repeated skipped key: err = %v; want it refused", err)
	}
}
