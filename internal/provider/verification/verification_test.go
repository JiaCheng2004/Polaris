package verification

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func models(names ...string) map[string]config.ModelConfig {
	configured := map[string]config.ModelConfig{}
	for _, name := range names {
		configured[name] = config.ModelConfig{Modality: modality.ModalityChat, Capabilities: []modality.Capability{modality.CapabilityStreaming}}
	}
	return configured
}

func TestBuildReport(t *testing.T) {
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"openai":    {APIKey: "key", Models: models("gpt-5.4")},
			"anthropic": {Models: models("claude-sonnet-4-6")}, // no credentials
		},
		Routing: config.RoutingConfig{
			Aliases:   map[string]string{"default-chat": "openai/gpt-5.4", "disabled-chat": "anthropic/claude-sonnet-4-6"},
			Selectors: map[string]config.RoutingSelector{"any-chat": {Modality: modality.ModalityChat, Providers: []string{"anthropic", "openai"}}},
		},
	}
	report, err := BuildReport(cfg, []string{"a warning from loading"})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Valid() || report.Counts != (CountSummary{Strict: 2}) {
		t.Fatalf("report = %+v", report)
	}
	want := `Polaris configured model verification

Counts
  strict:  2
  opt_in:  0
  skipped: 0

Providers
  - anthropic [disabled] strict=1 opt_in=0 skipped=0
  - openai [enabled] strict=1 opt_in=0 skipped=0

Models
  - anthropic/claude-sonnet-4-6 (chat, ga, strict, disabled)
  - openai/gpt-5.4 (chat, ga, strict, enabled)

Aliases
  - default-chat -> openai/gpt-5.4 (ga, strict)
  - disabled-chat -> anthropic/claude-sonnet-4-6 (ga, strict)

Selectors
  - any-chat -> anthropic/claude-sonnet-4-6 (ga, strict)

Warnings
  - a warning from loading
  - providers without complete credentials are switched off: anthropic
`
	if got := report.Text(); got != want {
		t.Errorf("Text() =\n%s\nwant\n%s", got, want)
	}
	encoded, err := report.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(encoded, &decoded); err != nil || decoded.Text() != want {
		t.Errorf("JSON() does not carry the whole report: %v", err)
	}
}

func TestBuildReportListsProblems(t *testing.T) {
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{"openai": {APIKey: "key", Models: models("not-in-catalog")}},
		Routing: config.RoutingConfig{
			Aliases:   map[string]string{"typo": "openai/not-in-catalogue"},
			Selectors: map[string]config.RoutingSelector{"none": {Modality: modality.ModalityImage}},
		},
	}
	report, err := BuildReport(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"alias typo points to unavailable model openai/not-in-catalogue",
		"selector none did not match any enabled model and was skipped",
	}
	if report.Valid() || !slices.Equal(report.Problems, want) {
		t.Fatalf("problems = %q, want %q", report.Problems, want)
	}
	if len(report.Aliases) != 0 || len(report.Selectors) != 0 {
		t.Errorf("report lists names that lead nowhere: %+v", report)
	}

	cfg.Routing = config.RoutingConfig{}
	if report, err = BuildReport(cfg, nil); err != nil || !report.Valid() || !strings.Contains(report.Text(), "openai/not-in-catalog (chat, skipped, enabled)") {
		t.Errorf("a model that only the operator describes: %v, %s", err, report.Text())
	}
}
