package config

import (
	"strings"
	"testing"
)

func TestSecret_Resolves(t *testing.T) {
	env := map[string]string{"TOKEN_ENV": "from-env"}
	getenv := func(k string) string { return env[k] }
	tests := []struct {
		name    string
		content string // written to a file when non-empty
		envName string
		want    string
	}{
		{"file wins over env", "from-file", "TOKEN_ENV", "from-file"},
		{"trailing LF trimmed", "tok\n", "", "tok"},
		{"trailing CRLF trimmed", "tok\r\n", "", "tok"},
		{"several trailing newlines trimmed", "tok\n\r\n\n", "", "tok"},
		{"spaces are kept", "  tok  \n", "", "  tok  "},
		{"env fallback", "", "TOKEN_ENV", "from-env"},
		{"unset env is empty", "", "UNSET_ENV", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			file := ""
			if tt.content != "" {
				file = writeTemp(t, tt.content)
			}

			// Act
			got, err := Secret(file, tt.envName, getenv)

			// Assert
			if err != nil {
				t.Fatalf("Secret() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("Secret() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSecret_RejectsBadFilesWithoutLeakingContent(t *testing.T) {
	const hidden = "zz-hidden-zz"
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"empty file", "", "empty"},
		{"only newlines", "\r\n\n", "empty"},
		{"NUL byte", hidden + "\x00x", "control character"},
		{"embedded newline", hidden + "\nsecond-line", "control character"},
		{"tab", hidden + "\tx", "control character"},
		{"escape", "\x1b[2J" + hidden, "control character"},
		{"oversize", hidden + strings.Repeat("x", maxSecretBytes), "larger than"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			file := writeTemp(t, tt.content)

			// Act
			got, err := Secret(file, "TOKEN_ENV", func(string) string { return "env" })

			// Assert
			if err == nil {
				t.Fatalf("Secret() = %q, want error", got)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err, tt.want)
			}
			if strings.Contains(err.Error(), hidden) {
				t.Errorf("error %q leaks the secret", err)
			}
		})
	}
}

func TestSecret_MissingFile(t *testing.T) {
	_, err := Secret("/nonexistent/secret", "", func(string) string { return "env" })

	if err == nil {
		t.Error("Secret() = nil error for a missing file")
	}
}
