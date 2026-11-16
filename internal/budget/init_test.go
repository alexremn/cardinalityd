package budget

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/alexremn/cardinalityd/internal/report"
)

func TestWithHeadroom(t *testing.T) {
	tests := []struct{ n, percent, want uint64 }{
		{0, 20, 1},
		{0, 0, 1},
		{1, 0, 1},
		{1, 20, 2},
		{10, 10, 11},
		{10, 0, 10},
		{99, 1, 100},
		{100, 1000, 1100},
		{12_345, 20, 14_814},
		{math.MaxUint64 / 2, 1000, math.MaxUint64},
		{math.MaxUint64, 1, math.MaxUint64},
		{math.MaxUint64, 0, math.MaxUint64},
	}
	for _, tt := range tests {
		if got := withHeadroom(tt.n, tt.percent); got != tt.want {
			t.Errorf("withHeadroom(%d, %d) = %d, want %d", tt.n, tt.percent, got, tt.want)
		}
	}
}

func TestCentsUp(t *testing.T) {
	tests := []struct {
		usd  float64
		want uint64
	}{
		{0.0001, 1}, {0.01, 1}, {0.011, 2}, {1.13, 113}, {0.57, 57}, {12, 1200}, {1e300, math.MaxUint64},
	}
	for _, tt := range tests {
		got := centsUp(tt.usd)
		if got != tt.want || (got < math.MaxUint64 && float64(got)/100 < tt.usd) {
			t.Errorf("centsUp(%v) = %d, want %d", tt.usd, got, tt.want)
		}
	}
}

func mustInit(t *testing.T, r report.Report, headroom uint64) (doc string, warnings []string) {
	t.Helper()
	out, warnings, err := Init(r, headroom)
	if err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	return string(out), warnings
}

// assertRoundTrip checks that the starter budget passes the report it was
// written from.
func assertRoundTrip(t *testing.T, r report.Report, doc string) *Budget {
	t.Helper()
	b := mustLoad(t, doc)
	res, err := Evaluate(context.Background(), Input{Now: now, Budget: b, Report: r})
	if err != nil {
		t.Fatalf("Evaluate() error = %v\n%s", err, doc)
	}
	if res.Summary.Denied != 0 || res.Summary.Warned != 0 || res.Result != Pass {
		t.Fatalf("the starter budget fails its own report: %q\n%s", brief(res), doc)
	}
	return b
}

func TestInit_Content(t *testing.T) {
	r := withFindings(reportOf(
		metric("b_total", 30, label("user_id", 30), label("method", 4)),
		metric("a_info", 1),
		metric("partial", 10, label("x", 10)),
		metric("weird*name", 7, label("id", 7)),
	), finding("b_total", "user_id", "uuid", 0.9), finding("b_total", "user_id", "numeric-id", 0.6), finding("weird*name", "id", "uuid", 0.9))
	r.Metrics[2].Complete = false
	r.Summary.TotalEstimatedMonthlyCostUSD = 1.234
	r.Owners = []report.Owner{{Owner: "search", Series: 4}, {Owner: "payments", Series: 40, EstimatedMonthlyCostUSD: 0.5}, {Owner: "", Series: 8}}

	doc, warnings := mustInit(t, r, 10)

	for _, want := range []string{
		"# Starter budget written by `cardinalityd budget init` from a scrape report generated at 2026-11-14T11:00:00Z,\n# with 10% headroom",
		"version: 1\npricing: selfhosted\n",
		"defaults:\n  max_series: 33\n  max_label_values: 33\n  findings: deny\n  new_metrics: allow\n  new_labels: deny\n  # ignore_labels: [job, instance, pod]\n",
		"total:\n  max_series: 53\n  max_monthly_cost_usd: 1.37\n",
		"  - match: a_info\n    max_series: 2\n    labels:\n      allowed: []\n",
		"  - match: b_total\n    max_series: 33\n    labels:\n      allowed: [method, user_id]\n      max_values: {method: 5, user_id: 33}\n",
		"  # Incomplete in the report: its caps may be too low, and it has no allowed list, since its labels are only partly known.\n" +
			"  - match: partial\n    max_series: 11\n    labels:\n      max_values: {x: 11}\n",
		"# No rule for these metrics: their names contain *, which would act as a pattern\n" +
			"# and govern other metrics, so the defaults apply to them.\n#   \"weird*name\"\n",
		"owners:\n  - owner: payments\n    max_series: 44\n    max_monthly_cost_usd: 0.55\n  - owner: search\n    max_series: 5\n",
		"  - metric: b_total\n    label: user_id\n    reason: 'placeholder: the report flags this label (numeric-id, uuid); replace this with why it is accepted'\n",
		"  - metric: weird*name\n    label: id\n",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the starter budget lacks\n%s\n---\n%s", want, doc)
		}
	}
	if strings.Contains(doc, "match: weird*name") {
		t.Error("a metric whose name contains * got a rule")
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], "1 incomplete metric") || !strings.Contains(warnings[1], `"weird*name"`) {
		t.Errorf("warnings = %q", warnings)
	}
	assertRoundTrip(t, r, doc)
}

func TestInit_PartialReportLeavesOwnersOut(t *testing.T) {
	r := reportOf(metric("m", 10))
	r.Summary.TotalSeries = 100
	r.Owners = []report.Owner{{Owner: "payments", Series: 10, EstimatedMonthlyCostUSD: 1}}

	doc, warnings := mustInit(t, r, 20)

	if !strings.Contains(doc, "# The owners of the report are left out: it analysed 10 of 100 series") || !strings.Contains(doc, "owners: []\n") {
		t.Errorf("owners of a partial report:\n%s", doc)
	}
	if len(warnings) != 1 || warnings[0] != "the report analysed only 10 of the 100 series of its source, "+
		"so the defaults and caps of the starter budget describe the analysed metrics only" {
		t.Errorf("warnings = %q", warnings)
	}
	if strings.Contains(doc, "pricing") {
		t.Errorf("pricing without a cost cap, or warnings %q:\n%s", warnings, doc)
	}
	assertRoundTrip(t, r, doc)
}

func TestInit_HeadroomZeroStillPasses(t *testing.T) {
	r := withFindings(reportOf(metric("m", 10, label("l", 10))), finding("m", "l", "uuid", 0.9))
	r.Summary.TotalEstimatedMonthlyCostUSD = 0.0123

	doc, _ := mustInit(t, r, 0)

	if !strings.Contains(doc, "max_series: 10\n") || !strings.Contains(doc, "max_monthly_cost_usd: 0.02\n") {
		t.Errorf("caps without headroom:\n%s", doc)
	}
	assertRoundTrip(t, r, doc)
}

func TestInit_OldReportWithoutTotalCost(t *testing.T) {
	r := reportOf(metric("m", 10))
	r.Summary.EstimatedMonthlyCostUSD = 2

	doc, _ := mustInit(t, r, 20)

	if !strings.Contains(doc, "max_monthly_cost_usd: 2.40\n") {
		t.Errorf("the cost of the analysed series is the total of a complete old report:\n%s", doc)
	}
}

func TestInit_Refuses(t *testing.T) {
	// More labels than an allowed list may hold; make scale also checks more
	// metrics than rules.
	wide := metric("m", 1)
	for i := range maxListEntries + 1 {
		wide.Labels = append(wide.Labels, label(fmt.Sprintf("l%d", i), 1))
	}
	unpriced := reportOf(metric("m", 1))
	unpriced.Pricing.Provider, unpriced.Summary.TotalEstimatedMonthlyCostUSD = "", 1
	tests := []struct {
		name         string
		r            report.Report
		want         []string
		fewerMetrics bool
	}{
		{"a report without metrics", reportOf(), []string{"no metrics"}, false},
		{"more labels than an allowed list holds", reportOf(wide), []string{"1,000", "fewer metrics"}, true},
		{"a report without a pricing provider", unpriced, []string{"pricing", "must not be empty"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := Init(tt.r, 20)

			if err == nil {
				t.Fatal("Init() passed")
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
			if strings.Contains(err.Error(), "fewer metrics") != tt.fewerMetrics {
				t.Errorf("error %q: only a broken limit asks for fewer metrics", err)
			}
		})
	}
}

func TestInit_CommentsCannotBeEscaped(t *testing.T) {
	r := reportOf(metric("m", 1))
	r.Source.Type, r.GeneratedAt = "scrape\nversion: 2", "now\u2028pricing: x"

	doc, _ := mustInit(t, r, 20)

	if strings.Contains(doc, "\nversion: 2") || strings.Contains(doc, "\npricing") {
		t.Errorf("text from the report left its comment:\n%s", doc)
	}
}

func FuzzInit(f *testing.F) {
	seeds := [][3]string{
		{"http_requests_total", "path", "payments"},
		{"a*", "*", "*"},
		{"- x", "#y", "a: b"},
		{"'q\"", "\\n", "@team"},
		{"true", "null", "~"},
		{"m\u2028x", "l\u0085", "o\u202e"},
		{" lead", "trail ", "\t"},
		{"x\ny", "a\r\nb", "\x00"},
		{"*ab*", "&anchor", "!tag"},
		{"%TAG", "---", "..."},
		{"##[add-mask]m", "::error::l", "##[group]\u202e"},
		{"a ##[error]b", " ::warning::x", "\t::notice::o"},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1], s[2], uint64(7), uint64(3), uint16(20))
	}
	f.Fuzz(func(t *testing.T, name, labelName, owner string, series, distinct uint64, headroom uint16) {
		// The rules report.Read applies to a report: valid UTF-8, as JSON
		// decoding guarantees, and non-empty, distinct names.
		for _, s := range []string{name, labelName, owner} {
			if s == "" || !utf8.ValidString(s) || len(s) > maxNameBytes {
				t.Skip()
			}
		}
		if name == "other" {
			t.Skip()
		}
		r := withFindings(reportOf(metric(name, series, label(labelName, distinct)), metric("other", 1)), finding(name, labelName, "uuid", 0.9))
		// Costs stay within what a bill can be; a cap of an absurd cost is
		// pinned below it, which fails the check rather than passing it.
		r.Owners = []report.Owner{{Owner: owner, Series: series, EstimatedMonthlyCostUSD: float64(distinct%1_000_000) / 7}}
		r.Summary.TotalEstimatedMonthlyCostUSD = float64(series%1_000_000_000) / 3

		doc, _, err := Init(r, uint64(headroom%1001))
		if err != nil {
			t.Fatalf("Init() error = %v", err)
		}
		b := assertRoundTrip(t, r, string(doc))
		if !strings.Contains(name, "*") && b.rules[b.ruleFor(name)].match != name {
			t.Fatalf("the rule of %q reads back as %q", name, b.rules[b.ruleFor(name)].match)
		}
		if w := b.waivers[0]; w.metric != name || w.label != labelName || b.owners[0].Owner != owner {
			t.Fatalf("names read back as %q, %q, %q", w.metric, w.label, b.owners[0].Owner)
		}
		assertNoCommandLine(t, string(doc))
	})
}

// hostileForInit is a report with 25 metrics whose names contain * and n
// heuristic names on one label.
func hostileForInit(n int) report.Report {
	metrics := make([]report.Metric, 0, 26)
	metrics = append(metrics, metric("plain", 1, label("l", 1)))
	for i := range 25 {
		metrics = append(metrics, metric(fmt.Sprintf("star_%02d_*", i), 1))
	}
	findings := make([]report.Finding, 0, n)
	for i := range n {
		findings = append(findings, finding("plain", "l", fmt.Sprintf("heuristic-%06d", i), 0.9))
	}
	return withFindings(reportOf(metrics...), findings...)
}

// assertBoundedInit checks what a hostile report can make the starter
// budget hold: 20 names in a comment, one warning, and a reason within its
// limit, however many there are.
func assertBoundedInit(t *testing.T, r report.Report, doc string, warnings []string) {
	t.Helper()
	if n := strings.Count(doc, "# No rule for metric"); n != 0 {
		t.Errorf("%d comment lines of their own, want one list", n)
	}
	if strings.Count(doc, "#   \"star_") != maxListedNames || !strings.Contains(doc, `"star_19_*"`) || !strings.Contains(doc, "and 5 more") {
		t.Errorf("the comment does not list 20 names and the count of the others:\n%s", doc[:min(len(doc), 3000)])
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "25 metrics") || !strings.Contains(warnings[0], `"star_00_*"`) {
		t.Errorf("warnings = %q, want one with the count and the first name", warnings)
	}
	b := assertRoundTrip(t, r, doc)
	if reason := b.waivers[0].reason; len(reason) > maxReasonBytes || !strings.Contains(reason, "heuristic-000000") || !strings.Contains(reason, "more") {
		t.Errorf("reason of %d bytes: %q", len(reason), reason)
	}
}

// TestInit_BoundsWhatAHostileReportCanMakeItWrite: make scale runs the same
// with 100,000 heuristic names.
func TestInit_BoundsWhatAHostileReportCanMakeItWrite(t *testing.T) {
	r := hostileForInit(2_000)

	doc, warnings := mustInit(t, r, 20)

	assertBoundedInit(t, r, doc, warnings)
}

// assertNoCommandLine fails when a line could be a GitHub Actions workflow
// command: "##[" anywhere, or "::" at its start after white space. It is
// stricter than the runner, which also needs a known command name. It also
// refuses raw characters that are not printable, such as bidi controls.
func assertNoCommandLine(t *testing.T, doc string) {
	t.Helper()
	for i, line := range strings.Split(doc, "\n") {
		if strings.Contains(line, "##[") || strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "::") {
			t.Fatalf("line %d can be a workflow command: %q", i+1, line)
		}
		if strings.ContainsFunc(line, func(r rune) bool { return !unicode.IsPrint(r) }) {
			t.Fatalf("line %d has a raw character that is not printable: %q", i+1, line)
		}
	}
}

func TestInit_NoLineIsAWorkflowCommand(t *testing.T) {
	metricName, labelName, owner := "##[add-mask]m", "::error::l##[group]", "##[warning]o\u202ex"
	r := withFindings(reportOf(metric(metricName, 3, label(labelName, 3)), metric("::notice::*", 1)),
		finding(metricName, labelName, "##[error]h", 0.9))
	r.Source.Type, r.GeneratedAt = "##[endgroup]", "::stop-commands::t"
	r.Owners = []report.Owner{{Owner: owner, Series: 4}}

	doc, _ := mustInit(t, r, 20)

	assertNoCommandLine(t, doc)
	b := assertRoundTrip(t, r, doc)
	if b.rules[0].match != metricName || b.waivers[0].label != labelName || b.owners[0].Owner != owner ||
		!strings.Contains(b.waivers[0].reason, "##[error]h") {
		t.Errorf("names read back as %q, %q, %q, %q", b.rules[0].match, b.waivers[0].label, b.owners[0].Owner, b.waivers[0].reason)
	}
}

func TestPlaceholderReason_FitsTheLimit(t *testing.T) {
	huge := strings.Repeat("h", maxReasonBytes)

	if got := placeholderReason([]string{huge}); len(got) > maxReasonBytes || !strings.Contains(got, "(1 heuristic)") {
		t.Errorf("placeholderReason(one huge name) = %q", got)
	}
	if got := centsUp(math.Nextafter(0.35, 1)); got != 36 {
		t.Errorf("centsUp(0.35000000000000003) = %d, want 36: 35 cents are less", got)
	}
}
