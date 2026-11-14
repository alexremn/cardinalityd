package config

import (
	"strings"
	"testing"
)

func TestParseHeader_Valid(t *testing.T) {
	tests := []struct {
		in   string
		want Header
	}{
		{"X-Scope: tenant-1", Header{"X-Scope", "tenant-1"}},
		{"X: a:b", Header{"X", "a:b"}},
		{"X:no-space", Header{"X", "no-space"}},
		{"X: \t padded \t ", Header{"X", "padded"}},
		{"X:", Header{"X", ""}},
		{"X: inner  spaces kept", Header{"X", "inner  spaces kept"}},
		{"!#$%&'*+-.^_`|~09azAZ: v", Header{"!#$%&'*+-.^_`|~09azAZ", "v"}},
		{"Authorization: Bearer x", Header{"Authorization", "Bearer x"}},
		{"X: ünïcode", Header{"X", "ünïcode"}},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseHeader(tt.in)

			if err != nil {
				t.Fatalf("ParseHeader(%q) error = %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("ParseHeader(%q) = %+v, want %+v", tt.in, got, tt.want)
			}
		})
	}
}

func TestParseHeader_InvalidNeverEchoesValue(t *testing.T) {
	const hidden = "zz-hidden-zz"
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"missing colon", "Authorization Bearer " + hidden, "Name: value"},
		{"empty name", ": " + hidden, "token"},
		{"space in name", "Bad Name: " + hidden, "token"},
		{"space before colon", "X-A : " + hidden, "token"},
		{"non-ASCII name", "Ünï: " + hidden, "token"},
		{"CRLF injection", "X-A: " + hidden + "\r\nX-Injected: 1", `"X-A"`},
		{"bare LF", "X-A: " + hidden + "\nmore", "control character"},
		{"DEL", "X-A: " + hidden + "\x7f", "control character"},
		{"C1 control", "X-A: " + hidden + "\u0085", "control character"},
		{"Host", "Host: " + hidden, `"Host"`},
		{"host lower case", "host: " + hidden, `"host"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseHeader(tt.in)

			if err == nil {
				t.Fatalf("ParseHeader(%q) = %+v, want error", tt.in, got)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err, tt.want)
			}
			if strings.Contains(err.Error(), hidden) {
				t.Errorf("error %q echoes the value", err)
			}
		})
	}
}
