package modality

import "testing"

func TestNearestEffort(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		effort string
		known  []string
		want   string
	}{
		{"", []string{"low", "high"}, ""},
		{"minimal", []string{"low", "high"}, "low"},
		{"low", []string{"low", "high"}, "low"},
		{"medium", []string{"low", "high"}, "low"},
		{"high", []string{"low", "high"}, "high"},
		{"max", []string{"low", "high"}, "high"},
		{"xhigh", []string{"low", "medium", "high", "max"}, "high"},
		{"max", []string{"low", "medium", "high", "max"}, "max"},
		{"xhigh", nil, "xhigh"},
		{"none", []string{"low", "high"}, "none"},
		{"minimal", []string{"none", "low", "high"}, "low"},
		{"low", []string{"none", "high"}, "high"},
		{"low", []string{"none"}, "low"},
	} {
		if got := NearestEffort(test.effort, test.known); got != test.want {
			t.Errorf("NearestEffort(%q, %v) = %q, want %q", test.effort, test.known, got, test.want)
		}
	}
}

func TestReasoningEffort(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		options *ReasoningOptions
		effort  string
		budget  int
	}{
		{nil, "", 0},
		{&ReasoningOptions{}, "", 0},
		{&ReasoningOptions{Effort: " High "}, "high", 8192},
		{&ReasoningOptions{Effort: "low", BudgetTokens: 5}, "low", 5},
		{&ReasoningOptions{Effort: "much"}, "", 0},
		{&ReasoningOptions{Effort: "None"}, NoReasoning, 0},
		{&ReasoningOptions{Effort: "high", Disabled: true}, NoReasoning, 0},
	} {
		if effort, budget := ReasoningEffort(test.options), ReasoningBudgetTokens(test.options); effort != test.effort || budget != test.budget {
			t.Errorf("%+v: %q with %d tokens, want %q with %d", test.options, effort, budget, test.effort, test.budget)
		}
	}
}
