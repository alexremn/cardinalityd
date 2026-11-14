package config

import (
	"errors"
	"fmt"
	"strings"
)

// Header is one extra HTTP request header.
type Header struct{ Name, Value string }

// nameSymbols are the non-alphanumeric characters RFC 7230 allows in a
// header name.
const nameSymbols = "!#$%&'*+-.^_`|~"

// ParseHeader parses "Name: value".
func ParseHeader(s string) (Header, error) {
	name, value, ok := strings.Cut(s, ":")
	if !ok {
		return Header{}, errors.New(`header must have the form "Name: value"`)
	}
	h := Header{Name: name, Value: strings.Trim(value, " \t")}
	if err := h.validate(); err != nil {
		return Header{}, err
	}
	return h, nil
}

// validate never puts the value in an error: it may be a credential. An
// invalid name is not echoed either, since a mistyped header can put the
// credential into the name.
func (h Header) validate() error {
	if !isToken(h.Name) {
		return errors.New("header name must be a non-empty token of letters, digits and " + nameSymbols)
	}
	if strings.EqualFold(h.Name, "Host") {
		return fmt.Errorf("header %q cannot be set", h.Name)
	}
	if hasControl(h.Value) {
		return fmt.Errorf("header %q: value contains a control character", h.Name)
	}
	return nil
}

func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		alnum := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
		if !alnum && strings.IndexByte(nameSymbols, c) < 0 {
			return false
		}
	}
	return true
}
