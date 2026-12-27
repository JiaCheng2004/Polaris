package main

import (
	"strings"
	"testing"
	"time"
)

func TestSymbolFromLinesFindsPackageConstants(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		line  int
		want  string
	}{
		{
			name: "grouped constant",
			lines: []string{
				"package example",
				"const (",
				"\tUsageDimensionInputTextTokens = \"tokens.input.text\"",
				")",
			},
			line: 2,
			want: "UsageDimensionInputTextTokens",
		},
		{
			name: "typed single constant",
			lines: []string{
				"package example",
				"const StatusReady Status = \"ready\"",
			},
			line: 1,
			want: "StatusReady",
		},
		{
			name: "local assignment remains function scoped",
			lines: []string{
				"package example",
				"func calculate() {",
				"\tvalue = 1",
				"}",
			},
			line: 2,
			want: "calculate",
		},
		{
			name: "method",
			lines: []string{
				"package example",
				"func (s *store) save() error {",
				"\treturn nil",
				"}",
			},
			line: 2,
			want: "save",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := symbolFromLines(test.lines, test.line); got != test.want {
				t.Fatalf("symbolFromLines() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestValidateReportRejectsIncompleteAnalysis(t *testing.T) {
	valid := gosecReport{
		AnalysisErrors: map[string][]gosecAnalysisError{},
		Issues:         []gosecIssue{{RuleID: "G101", Severity: "LOW", Confidence: "HIGH", File: "example.go", Line: "1"}},
		Stats:          gosecStats{Files: 1, Lines: 1, Found: 1},
		Version:        "test",
	}
	if err := validateReport(valid, 1); err != nil {
		t.Fatalf("valid finding report rejected: %v", err)
	}

	tests := []struct {
		name   string
		report gosecReport
		status int
		want   string
	}{
		{
			name:   "scanner failure with empty result",
			report: gosecReport{Version: "test", Stats: gosecStats{Files: 1, Lines: 1}},
			status: 1,
			want:   "exited 1 without findings",
		},
		{
			name:   "unexpected scanner status",
			report: valid,
			status: 2,
			want:   "scanner failure status 2",
		},
		{
			name:   "missing scanner version",
			report: gosecReport{Stats: gosecStats{Files: 1, Lines: 1}},
			want:   "empty scanner version",
		},
		{
			name: "analysis error",
			report: gosecReport{
				AnalysisErrors: map[string][]gosecAnalysisError{"broken.go": {{Line: 7, Column: 2, Error: "undefined symbol"}}},
				Stats:          gosecStats{Files: 1, Lines: 10},
				Version:        "test",
			},
			want: "Go analysis error",
		},
		{
			name:   "no analyzed source",
			report: gosecReport{Version: "test"},
			want:   "analyzed no source files",
		},
		{
			name: "stats mismatch",
			report: gosecReport{
				Issues:  []gosecIssue{{RuleID: "G101", Severity: "LOW", Confidence: "HIGH", File: "example.go", Line: "1"}},
				Stats:   gosecStats{Files: 1, Lines: 1, Found: 0},
				Version: "test",
			},
			want: "stats report",
		},
		{
			name: "invalid finding line",
			report: gosecReport{
				Issues:  []gosecIssue{{RuleID: "G101", Severity: "LOW", Confidence: "HIGH", File: "example.go", Line: "not-a-line"}},
				Stats:   gosecStats{Files: 1, Lines: 1, Found: 1},
				Version: "test",
			},
			status: 1,
			want:   "invalid line",
		},
		{
			name: "invalid severity",
			report: gosecReport{
				Issues:  []gosecIssue{{RuleID: "G101", Severity: "UNKNOWN", Confidence: "HIGH", File: "example.go", Line: "1"}},
				Stats:   gosecStats{Files: 1, Lines: 1, Found: 1},
				Version: "test",
			},
			status: 1,
			want:   "invalid severity",
		},
		{
			name: "invalid confidence",
			report: gosecReport{
				Issues:  []gosecIssue{{RuleID: "G101", Severity: "LOW", Confidence: "UNKNOWN", File: "example.go", Line: "1"}},
				Stats:   gosecStats{Files: 1, Lines: 1, Found: 1},
				Version: "test",
			},
			status: 1,
			want:   "invalid confidence",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateReport(test.report, test.status)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validateReport() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestMatchAllowlistRequiresExactNormalizedSnippet(t *testing.T) {
	entry := allowlistEntry{
		RuleID:  "G404",
		File:    "internal/retry.go",
		Symbol:  "backoff",
		Snippet: "return randomDelay()",
	}
	issue := enrichedIssue{
		RuleID:  "G404",
		RelFile: entry.File,
		Symbol:  entry.Symbol,
		Snippet: entry.Snippet,
	}
	if got := matchAllowlist(issue, []allowlistEntry{entry}); got != 0 {
		t.Fatalf("exact match index = %d, want 0", got)
	}

	issue.Snippet += " // changed behavior"
	if got := matchAllowlist(issue, []allowlistEntry{entry}); got != -1 {
		t.Fatalf("changed snippet index = %d, want -1", got)
	}
}

func TestNormalizeAllowlistRequiresOwnerAndUnexpiredDate(t *testing.T) {
	now := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	valid := allowlistEntry{
		RuleID:    "G101",
		File:      "internal/example.go",
		Symbol:    "Example",
		Snippet:   "const Example = \"token\"",
		Rationale: "Known false positive.",
		Owner:     "@security-owner",
		ExpiresOn: "2026-10-31",
	}
	entries, err := normalizeAllowlist([]allowlistEntry{valid}, now)
	if err != nil || len(entries) != 1 {
		t.Fatalf("normalizeAllowlist() = (%v, %v), want one valid entry", entries, err)
	}

	missingOwner := valid
	missingOwner.Owner = ""
	if _, err := normalizeAllowlist([]allowlistEntry{missingOwner}, now); err == nil || !strings.Contains(err.Error(), "owner") {
		t.Fatalf("missing owner error = %v", err)
	}

	expired := valid
	expired.ExpiresOn = "2026-07-10"
	if _, err := normalizeAllowlist([]allowlistEntry{expired}, now); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired entry error = %v", err)
	}

	tooLong := valid
	tooLong.ExpiresOn = "2027-01-12"
	if _, err := normalizeAllowlist([]allowlistEntry{tooLong}, now); err == nil || !strings.Contains(err.Error(), "six months") {
		t.Fatalf("overlong exception error = %v", err)
	}

	if _, err := normalizeAllowlist([]allowlistEntry{valid, valid}, now); err == nil || !strings.Contains(err.Error(), "duplicates") {
		t.Fatalf("duplicate entry error = %v", err)
	}
}

func TestDecodeAllowlistRejectsUnknownFieldsAndTrailingData(t *testing.T) {
	valid := []byte(`{"entries":[]}`)
	if _, err := decodeAllowlist(valid); err != nil {
		t.Fatalf("valid allowlist rejected: %v", err)
	}
	if _, err := decodeAllowlist([]byte(`{"entries":[],"typo":true}`)); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("unknown field error = %v", err)
	}
	if _, err := decodeAllowlist([]byte(`{"entries":[]} {"entries":[]}`)); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("trailing data error = %v", err)
	}
}
