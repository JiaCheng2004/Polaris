package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type gosecReport struct {
	AnalysisErrors map[string][]gosecAnalysisError `json:"Golang errors"`
	Issues         []gosecIssue                    `json:"Issues"`
	Stats          gosecStats                      `json:"Stats"`
	Version        string                          `json:"GosecVersion"`
}

type gosecAnalysisError struct {
	Line   int    `json:"line"`
	Column int    `json:"column"`
	Error  string `json:"error"`
}

type gosecStats struct {
	Files int `json:"files"`
	Lines int `json:"lines"`
	Found int `json:"found"`
}

type gosecIssue struct {
	RuleID     string `json:"rule_id"`
	Severity   string `json:"severity"`
	Confidence string `json:"confidence"`
	Details    string `json:"details"`
	File       string `json:"file"`
	Line       string `json:"line"`
	Code       string `json:"code"`
}

type allowlist struct {
	Entries []allowlistEntry `json:"entries"`
}

type allowlistEntry struct {
	RuleID    string `json:"rule_id"`
	File      string `json:"file"`
	Symbol    string `json:"symbol"`
	Snippet   string `json:"snippet"`
	Rationale string `json:"rationale"`
	Owner     string `json:"owner"`
	ExpiresOn string `json:"expires_on"`
}

type enrichedIssue struct {
	gosecIssue
	RelFile string
	LineNo  int
	Symbol  string
	Snippet string
}

func main() {
	reportPath := flag.String("report", "", "gosec JSON report path")
	allowlistPath := flag.String("allowlist", "config/security/gosec_allowlist.json", "security allowlist path")
	scannerExitCode := flag.Int("scanner-exit-code", 0, "gosec process exit code")
	flag.Parse()

	if strings.TrimSpace(*reportPath) == "" {
		exitf("missing -report")
	}

	report, err := readReport(*reportPath)
	if err != nil {
		exitf("read gosec report: %v", err)
	}
	if err := validateReport(report, *scannerExitCode); err != nil {
		exitf("invalid gosec analysis: %v", err)
	}
	allowed, err := readAllowlist(*allowlistPath)
	if err != nil {
		exitf("read allowlist: %v", err)
	}

	entries, err := normalizeAllowlist(allowed.Entries, time.Now())
	if err != nil {
		exitf("invalid security allowlist: %v", err)
	}

	matched := make([]bool, len(entries))
	var unsuppressed []enrichedIssue
	for _, rawIssue := range report.Issues {
		issue := enrichIssue(rawIssue)
		index := matchAllowlist(issue, entries)
		if index >= 0 {
			matched[index] = true
			continue
		}
		unsuppressed = append(unsuppressed, issue)
	}

	var stale []allowlistEntry
	for index, entry := range entries {
		if !matched[index] {
			stale = append(stale, entry)
		}
	}

	sortIssues(unsuppressed)
	if len(unsuppressed) > 0 {
		fmt.Fprintf(os.Stderr, "security-check failed: %d unsuppressed gosec finding(s)\n", len(unsuppressed))
		for _, issue := range unsuppressed {
			fmt.Fprintf(os.Stderr, "- %s %s/%s %s:%d %s\n", issue.RuleID, issue.Severity, issue.Confidence, issue.RelFile, issue.LineNo, issue.Details)
			if issue.Symbol != "" {
				fmt.Fprintf(os.Stderr, "  symbol: %s\n", issue.Symbol)
			}
			if issue.Snippet != "" {
				fmt.Fprintf(os.Stderr, "  code: %s\n", issue.Snippet)
			}
			fmt.Fprintln(os.Stderr, "  allowlist: missing")
		}
		os.Exit(1)
	}
	if len(stale) > 0 {
		fmt.Fprintf(os.Stderr, "security-check failed: %d stale allowlist entry/entries\n", len(stale))
		for _, entry := range stale {
			fmt.Fprintf(os.Stderr, "- %s %s %s (owner %s, expires %s)\n", entry.RuleID, entry.File, entry.Symbol, entry.Owner, entry.ExpiresOn)
			fmt.Fprintf(os.Stderr, "  snippet: %s\n", entry.Snippet)
			fmt.Fprintf(os.Stderr, "  rationale: %s\n", entry.Rationale)
		}
		os.Exit(1)
	}

	fmt.Printf("security-check passed: %d gosec finding(s), %d exact allowlist match(es), 0 unsuppressed\n", len(report.Issues), len(entries))
}

func readReport(path string) (gosecReport, error) {
	data, err := readRepoFile(path)
	if err != nil {
		return gosecReport{}, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return gosecReport{}, fmt.Errorf("report is empty")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return gosecReport{}, err
	}
	for _, field := range []string{"Golang errors", "Issues", "Stats", "GosecVersion"} {
		if _, ok := raw[field]; !ok {
			return gosecReport{}, fmt.Errorf("report is missing %q", field)
		}
	}
	var report gosecReport
	if err := json.Unmarshal(data, &report); err != nil {
		return gosecReport{}, err
	}
	return report, nil
}

func validateReport(report gosecReport, scannerExitCode int) error {
	if scannerExitCode < 0 {
		return fmt.Errorf("scanner exit code must be non-negative")
	}
	if scannerExitCode > 1 {
		return fmt.Errorf("gosec exited with scanner failure status %d", scannerExitCode)
	}
	if strings.TrimSpace(report.Version) == "" {
		return fmt.Errorf("gosec report has an empty scanner version")
	}
	if report.Stats.Files <= 0 || report.Stats.Lines <= 0 {
		return fmt.Errorf("gosec analyzed no source files (files=%d, lines=%d)", report.Stats.Files, report.Stats.Lines)
	}
	if report.Stats.Found != len(report.Issues) {
		return fmt.Errorf("gosec stats report %d finding(s), but Issues contains %d", report.Stats.Found, len(report.Issues))
	}

	var analysisErrors []string
	for file, fileErrors := range report.AnalysisErrors {
		for _, analysisErr := range fileErrors {
			analysisErrors = append(analysisErrors, fmt.Sprintf("%s:%d:%d: %s", normalizePath(file), analysisErr.Line, analysisErr.Column, strings.TrimSpace(analysisErr.Error)))
		}
	}
	sort.Strings(analysisErrors)
	if len(analysisErrors) > 0 {
		return fmt.Errorf("gosec reported %d Go analysis error(s): %s", len(analysisErrors), strings.Join(analysisErrors, "; "))
	}
	// gosec exits 1 when it found issues. A non-zero process status with no
	// findings or analysis diagnostics means the scanner itself failed; treating
	// that as a clean report would silently disable the gate.
	if scannerExitCode != 0 && len(report.Issues) == 0 {
		return fmt.Errorf("gosec exited %d without findings or analysis diagnostics", scannerExitCode)
	}
	for index, issue := range report.Issues {
		if strings.TrimSpace(issue.RuleID) == "" || strings.TrimSpace(issue.File) == "" || strings.TrimSpace(issue.Line) == "" ||
			strings.TrimSpace(issue.Severity) == "" || strings.TrimSpace(issue.Confidence) == "" {
			return fmt.Errorf("finding %d is missing rule_id, file, line, severity, or confidence", index)
		}
		if !validGosecRating(issue.Severity) {
			return fmt.Errorf("finding %d has invalid severity %q", index, issue.Severity)
		}
		if !validGosecRating(issue.Confidence) {
			return fmt.Errorf("finding %d has invalid confidence %q", index, issue.Confidence)
		}
		line, err := strconv.Atoi(strings.TrimSpace(issue.Line))
		if err != nil || line <= 0 {
			return fmt.Errorf("finding %d has invalid line %q", index, issue.Line)
		}
	}
	return nil
}

func validGosecRating(value string) bool {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "LOW", "MEDIUM", "HIGH":
		return true
	default:
		return false
	}
}

func readAllowlist(path string) (allowlist, error) {
	data, err := readRepoFile(path)
	if err != nil {
		return allowlist{}, err
	}
	return decodeAllowlist(data)
}

func decodeAllowlist(data []byte) (allowlist, error) {
	var allowed allowlist
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&allowed); err != nil {
		return allowlist{}, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return allowlist{}, fmt.Errorf("allowlist contains trailing JSON data")
	}
	return allowed, nil
}

func normalizeAllowlist(rawEntries []allowlistEntry, now time.Time) ([]allowlistEntry, error) {
	entries := make([]allowlistEntry, 0, len(rawEntries))
	seen := make(map[string]struct{}, len(rawEntries))
	today := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	for index, entry := range rawEntries {
		entry.RuleID = strings.TrimSpace(entry.RuleID)
		entry.File = normalizePath(entry.File)
		entry.Symbol = strings.TrimSpace(entry.Symbol)
		entry.Snippet = normalizeSnippet(entry.Snippet)
		entry.Rationale = strings.TrimSpace(entry.Rationale)
		entry.Owner = strings.TrimSpace(entry.Owner)
		entry.ExpiresOn = strings.TrimSpace(entry.ExpiresOn)
		if entry.RuleID == "" || entry.File == "" || entry.Symbol == "" || entry.Snippet == "" || entry.Rationale == "" || entry.Owner == "" || entry.ExpiresOn == "" {
			return nil, fmt.Errorf("entry %d must include rule_id, file, symbol, snippet, rationale, owner, and expires_on", index)
		}
		expires, err := time.Parse("2006-01-02", entry.ExpiresOn)
		if err != nil {
			return nil, fmt.Errorf("entry %d expires_on must be YYYY-MM-DD: %w", index, err)
		}
		if expires.Before(today) {
			return nil, fmt.Errorf("entry %d expired on %s (owner %s)", index, entry.ExpiresOn, entry.Owner)
		}
		if expires.After(today.AddDate(0, 6, 0)) {
			return nil, fmt.Errorf("entry %d expires more than six months from now (%s)", index, entry.ExpiresOn)
		}
		identity := strings.Join([]string{entry.RuleID, entry.File, entry.Symbol, entry.Snippet}, "\x00")
		if _, ok := seen[identity]; ok {
			return nil, fmt.Errorf("entry %d duplicates %s %s %s", index, entry.RuleID, entry.File, entry.Symbol)
		}
		seen[identity] = struct{}{}
		entries = append(entries, entry)
	}
	return entries, nil
}

func enrichIssue(issue gosecIssue) enrichedIssue {
	lineNo, _ := strconv.Atoi(strings.TrimSpace(issue.Line))
	relFile := normalizePath(issue.File)
	snippet := snippetAt(relFile, lineNo)
	return enrichedIssue{
		gosecIssue: issue,
		RelFile:    relFile,
		LineNo:     lineNo,
		Symbol:     symbolAt(relFile, lineNo),
		Snippet:    snippet,
	}
}

func matchAllowlist(issue enrichedIssue, entries []allowlistEntry) int {
	for index, entry := range entries {
		if issue.RuleID != entry.RuleID {
			continue
		}
		if issue.RelFile != entry.File {
			continue
		}
		if issue.Symbol != entry.Symbol {
			continue
		}
		if issue.Snippet != entry.Snippet {
			continue
		}
		return index
	}
	return -1
}

func symbolAt(path string, lineNo int) string {
	lines, err := readLines(path)
	if err != nil || lineNo <= 0 || lineNo > len(lines) {
		return ""
	}
	return symbolFromLines(lines, lineNo-1)
}

func symbolFromLines(lines []string, lineIndex int) string {
	if lineIndex < 0 || lineIndex >= len(lines) {
		return ""
	}

	funcPattern := regexp.MustCompile(`^\s*func\s+(?:\([^)]*\)\s*)?([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	singleConstPattern := regexp.MustCompile(`^\s*const\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	constValuePattern := regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\b[^=]*=`)
	constGroupPattern := regexp.MustCompile(`^\s*const\s*\(\s*$`)

	if matches := singleConstPattern.FindStringSubmatch(lines[lineIndex]); len(matches) == 2 {
		return matches[1]
	}
	if matches := constValuePattern.FindStringSubmatch(lines[lineIndex]); len(matches) == 2 {
		for i := lineIndex; i >= 0; i-- {
			if constGroupPattern.MatchString(lines[i]) {
				return matches[1]
			}
			// A function boundary proves the assignment was not a package-level
			// constant declaration, preventing local variables from being treated
			// as allowlistable symbols.
			if funcPattern.MatchString(lines[i]) {
				break
			}
		}
	}

	for i := lineIndex; i >= 0; i-- {
		matches := funcPattern.FindStringSubmatch(lines[i])
		if len(matches) == 2 {
			return matches[1]
		}
	}
	return ""
}

func snippetAt(path string, lineNo int) string {
	lines, err := readLines(path)
	if err != nil || lineNo <= 0 || lineNo > len(lines) {
		return ""
	}
	return normalizeSnippet(lines[lineNo-1])
}

func readLines(path string) ([]string, error) {
	data, err := readRepoFile(path)
	if err != nil {
		return nil, err
	}
	return strings.Split(string(data), "\n"), nil
}

func readRepoFile(path string) ([]byte, error) {
	cleanPath, err := cleanRepoPath(path)
	if err != nil {
		return nil, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(cwd, cleanPath)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(cwd)
	if err != nil {
		return nil, err
	}
	data, readErr := root.ReadFile(rel)
	closeErr := root.Close()
	if readErr != nil {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return data, nil
}

func cleanRepoPath(path string) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	cleanPath := filepath.Clean(path)
	rel, err := filepath.Rel(cwd, cleanPath)
	if err != nil {
		return "", err
	}
	if rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path %s is outside repository root", path)
	}
	return cleanPath, nil
}

func normalizePath(path string) string {
	path = filepath.ToSlash(strings.TrimSpace(path))
	cwd, err := os.Getwd()
	if err == nil {
		cwd = filepath.ToSlash(cwd)
		path = strings.TrimPrefix(path, cwd+"/")
	}
	return strings.TrimPrefix(path, "./")
}

func normalizeSnippet(value string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
}

func sortIssues(issues []enrichedIssue) {
	sort.Slice(issues, func(i, j int) bool {
		if issues[i].RuleID != issues[j].RuleID {
			return issues[i].RuleID < issues[j].RuleID
		}
		if issues[i].RelFile != issues[j].RelFile {
			return issues[i].RelFile < issues[j].RelFile
		}
		return issues[i].LineNo < issues[j].LineNo
	})
}

func exitf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
