package wildcard

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMatch(t *testing.T) {
	tests := []struct {
		pattern, name string
		want          bool
	}{
		{"*", "openai/gpt-6.2-sol", true},
		{"*", "", true},
		{"", "", true},
		{"", "a", false},
		{"openai/gpt-6.2-sol", "openai/gpt-6.2-sol", true},
		{"openai/gpt-6.2-sol", "openai/gpt-6-luna", false},
		{"openai/*", "openai/gpt-6.2-sol", true},
		{"openai/*", "anthropic/claude", false},
		{"openai/*", "openai/", true},
		{"fireworks/*", "fireworks/accounts/fireworks/models/glm-5p3", true},
		{"*-luna", "openai/gpt-6-luna", true},
		{"*/claude-*", "bedrock/claude-sonnet", true},
		{"*gpt*", "openai/gpt-6.2-sol", true},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "aXbY", false},
		{"**", "x/y", true},
		{"a**", "a", true},
		{"*a", "aaab", false},
		{"*ab", "aab", true},
		{"gpt-6", "gpt-6.2-sol", false},
		{"GPT", "gpt", false},
		{"a.c", "abc", false},
		{"*", "*", true},
		{"a*", "a*b", true},
	}
	for _, test := range tests {
		if got := Match(test.pattern, test.name); got != test.want {
			t.Errorf("Match(%q, %q) = %v, want %v", test.pattern, test.name, got, test.want)
		}
	}
}

func TestMatchTakesTimeProportionalToTheInput(t *testing.T) {
	name := strings.Repeat("a", 2_000)
	if Match(strings.Repeat("*a", 500)+"*b", name) {
		t.Fatal("pattern ending in b matched a name of only a")
	}
}

func FuzzMatch(f *testing.F) {
	for _, pattern := range []string{"", "*", "openai/*", "a*b*c", "**", "*-mini"} {
		for _, name := range []string{"", "openai/gpt-6.2-sol", "aXbYc", "x-mini"} {
			f.Add(pattern, name)
		}
	}
	f.Fuzz(func(t *testing.T, pattern, name string) {
		if len(pattern) > 200 || len(name) > 200 || !utf8.ValidString(pattern) || !utf8.ValidString(name) {
			t.Skip("the regexp oracle needs short, valid UTF-8")
		}
		expr := "(?s)^" + strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*") + "$"
		if got, want := Match(pattern, name), regexp.MustCompile(expr).MatchString(name); got != want {
			t.Fatalf("Match(%q, %q) = %v, want %v", pattern, name, got, want)
		}
	})
}

func TestValidate(t *testing.T) {
	for _, pattern := range []string{"*", "openai/*", "bedrock/anthropic.claude-3-5-sonnet-v2:0", "@cf/meta/*", "a b"} {
		if err := Validate(pattern); err != nil {
			t.Errorf("Validate(%q) = %v", pattern, err)
		}
	}
	for _, pattern := range []string{"", " ", " openai/*", "openai/*\n", "a\x00b", "gpt-?", "gpt-[34]*", "{a,b}", `openai/\*`} {
		if err := Validate(pattern); err == nil {
			t.Errorf("Validate(%q) accepted the pattern", pattern)
		}
	}
}
