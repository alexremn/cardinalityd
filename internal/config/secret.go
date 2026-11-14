package config

import (
	"fmt"
	"strings"
	"unicode"
)

const maxSecretBytes = 64 << 10

// Secret resolves a credential: the trimmed content of file when file is
// non-empty, otherwise the value of the environment variable env.
func Secret(file, env string, getenv func(string) string) (string, error) {
	if file == "" {
		return getenv(env), nil
	}
	data, err := readFile(file, maxSecretBytes)
	if err != nil {
		return "", fmt.Errorf("secret file: %w", err)
	}
	s := strings.TrimRight(string(data), "\r\n")
	if s == "" {
		return "", fmt.Errorf("secret file %s is empty", file)
	}
	if hasControl(s) {
		return "", fmt.Errorf("secret file %s contains a control character", file)
	}
	return s, nil
}

func hasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }
