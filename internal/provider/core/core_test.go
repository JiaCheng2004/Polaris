package core

import "testing"

func TestProviderModelName(t *testing.T) {
	for _, test := range []struct{ request, fallback, want string }{
		{"openai/gpt-6.2-sol", "", "gpt-6.2-sol"},
		{"openrouter/openai/gpt-5.4-mini", "openrouter/other", "openai/gpt-5.4-mini"},
		{"glm/GLM-5.1", "", "GLM-5.1"},
		{"", "moonshot/kimi-k2-turbo-preview", "kimi-k2-turbo-preview"},
		{"default-chat", "openai/gpt-6.2-sol", "gpt-6.2-sol"},
		{"gpt-6.2-sol", "", "gpt-6.2-sol"},
		{"", "gpt-6.2-sol", "gpt-6.2-sol"},
		{"", "", ""},
	} {
		if got := ProviderModelName(test.request, test.fallback); got != test.want {
			t.Errorf("ProviderModelName(%q, %q) = %q, want %q", test.request, test.fallback, got, test.want)
		}
	}
}

func TestFirstNonEmpty(t *testing.T) {
	if got := FirstNonEmpty("", " \t", " a ", "b"); got != " a " {
		t.Errorf("FirstNonEmpty() = %q, want the first value unchanged", got)
	}
	if got := FirstNonEmpty("", " "); got != "" {
		t.Errorf("FirstNonEmpty() = %q, want nothing", got)
	}
}
