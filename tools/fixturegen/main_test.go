package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/fixtures"
)

func expected(t *testing.T, spec fixtures.Spec) ([]byte, fixtures.Truth) {
	t.Helper()
	var buf bytes.Buffer
	truth, err := fixtures.Generate(&buf, spec)
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), truth
}

func TestRun_WritesExpositionToStdout(t *testing.T) {
	tests := []struct {
		name string
		args []string
		spec fixtures.Spec
	}{
		{"defaults", nil, fixtures.Spec{Seed: 1, Scale: fixtures.DefaultScale}},
		{"seed and scale", []string{"-seed", "4", "-scale", "3"}, fixtures.Spec{Seed: 4, Scale: 3}},
		{"explicit dash", []string{"-o", "-", "-scale", "2"}, fixtures.Spec{Seed: 1, Scale: 2}},
		{"mutate", []string{"-mutate", "-scale", "2"}, fixtures.Spec{Seed: 1, Scale: 2, Mutate: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var stdout, stderr bytes.Buffer
			want, _ := expected(t, tt.spec)

			// Act
			code := run(tt.args, &stdout, &stderr)

			// Assert
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("exit %d, stderr %q", code, stderr.String())
			}
			if !bytes.Equal(stdout.Bytes(), want) {
				t.Error("stdout differs from fixtures.Generate")
			}
		})
	}
}

func TestRun_WritesExpositionAndTruthFiles(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	outPath, truthPath := filepath.Join(dir, "metrics.prom"), filepath.Join(dir, "truth.json")
	wantOut, wantTruth := expected(t, fixtures.Spec{Seed: 9, Scale: 5})
	var stdout, stderr bytes.Buffer

	// Act
	code := run([]string{"-seed", "9", "-scale", "5", "-o", outPath, "-truth", truthPath}, &stdout, &stderr)

	// Assert
	if code != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("exit %d, stdout %d bytes, stderr %q", code, stdout.Len(), stderr.String())
	}
	gotOut, err := os.ReadFile(outPath)
	if err != nil || !bytes.Equal(gotOut, wantOut) {
		t.Fatalf("exposition file differs from fixtures.Generate (err %v)", err)
	}
	raw, err := os.ReadFile(truthPath)
	if err != nil {
		t.Fatal(err)
	}
	var gotTruth fixtures.Truth
	if err := json.Unmarshal(raw, &gotTruth); err != nil {
		t.Fatalf("truth is not JSON: %v", err)
	}
	if !reflect.DeepEqual(gotTruth, wantTruth) {
		t.Errorf("truth file\n got: %+v\nwant: %+v", gotTruth, wantTruth)
	}
	if !strings.HasPrefix(string(raw), "{\n  \"metrics\": [") || !strings.HasSuffix(string(raw), "}\n") {
		t.Errorf("truth is not indented JSON: %.40q", raw)
	}
}

func TestRun_InvalidScaleLeavesExistingFilesUntouched(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	outPath, truthPath := filepath.Join(dir, "golden.prom"), filepath.Join(dir, "truth.json")
	for _, p := range []string{outPath, truthPath} {
		if err := os.WriteFile(p, []byte("keep me"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr bytes.Buffer

	// Act
	code := run([]string{"-scale", "-1", "-o", outPath, "-truth", truthPath}, &stdout, &stderr)

	// Assert
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	for _, p := range []string{outPath, truthPath} {
		if got, err := os.ReadFile(p); err != nil || string(got) != "keep me" {
			t.Errorf("%s now holds %q (err %v)", p, got, err)
		}
	}
}

func TestRun_FullDiskFails(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full on this system")
	}
	for _, args := range [][]string{{"-o", "/dev/full"}, {"-o", os.DevNull, "-truth", "/dev/full"}} {
		// Arrange
		var stdout, stderr bytes.Buffer

		// Act
		code := run(args, &stdout, &stderr)

		// Assert
		if code != 1 || !strings.Contains(stderr.String(), "no space left") {
			t.Errorf("%v: exit %d, stderr %q", args, code, stderr.String())
		}
	}
}

var errBroken = errors.New("broken pipe")

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errBroken }

func TestRun_ExitCodes(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no", "such", "dir", "file")
	tests := []struct {
		name       string
		args       []string
		brokenOut  bool
		wantCode   int
		wantStderr string
	}{
		{"help", []string{"-h"}, false, 0, "-scale"},
		{"unknown flag", []string{"-nope"}, false, 2, "flag provided but not defined"},
		{"bad number", []string{"-scale", "many"}, false, 2, "invalid value"},
		{"positional argument", []string{"extra"}, false, 2, `unexpected argument "extra"`},
		{"negative scale", []string{"-scale", "-1"}, false, 1, "fixturegen: "},
		{"negative scale into a file", []string{"-scale", "-1", "-o", filepath.Join(t.TempDir(), "x.prom")}, false, 1, "fixturegen: "},
		{"unwritable output", []string{"-o", missing}, false, 1, "fixturegen: "},
		{"unwritable truth", []string{"-scale", "1", "-truth", missing}, false, 1, "fixturegen: "},
		{"stdout write fails", []string{"-scale", "1"}, true, 1, errBroken.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var stdout, stderr bytes.Buffer
			var out io.Writer = &stdout
			if tt.brokenOut {
				out = brokenWriter{}
			}

			// Act
			code := run(tt.args, out, &stderr)

			// Assert
			if code != tt.wantCode {
				t.Errorf("exit %d, want %d (stderr %q)", code, tt.wantCode, stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("stderr %q lacks %q", stderr.String(), tt.wantStderr)
			}
		})
	}
}
