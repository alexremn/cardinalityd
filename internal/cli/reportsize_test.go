package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/alexremn/cardinalityd/internal/report"
)

func TestWriteReportJSON_WarnsWhenTooLargeForTheReaders(t *testing.T) {
	tests := []struct {
		name     string
		limit    int
		wantWarn bool
	}{
		{"within what check reads", report.MaxFileBytes, false},
		{"larger than what check reads", 16, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := report.Report{Warnings: []string{"earlier"}}
			var stdout, stderr bytes.Buffer

			// Act
			warnings, err := writeReportJSON(&stdout, &stderr, r, tt.limit)

			// Assert: the warning is in the document, on stderr and counted.
			if err != nil {
				t.Fatal(err)
			}
			var doc struct{ Warnings []string }
			if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			warned := len(doc.Warnings) == 2 && strings.Contains(doc.Warnings[1], "larger than") &&
				len(warnings) == 2 && strings.Contains(stderr.String(), "warning: "+doc.Warnings[1])
			if warned != tt.wantWarn || doc.Warnings[0] != "earlier" || !strings.Contains(stderr.String(), "warning: earlier") {
				t.Errorf("document warnings %q, returned %q, stderr %q; want the size warning: %v",
					doc.Warnings, warnings, stderr.String(), tt.wantWarn)
			}
		})
	}
}
