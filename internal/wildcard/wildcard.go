// Package wildcard matches model names against patterns in which '*' stands
// for any text, including none and including '/'. Every other character matches
// itself.
package wildcard

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// Match reports whether the whole name matches pattern. An empty pattern
// matches only an empty name.
func Match(pattern, name string) bool {
	p, n := 0, 0
	star, resume := -1, 0
	for n < len(name) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, resume = p, n
			p++
		case p < len(pattern) && pattern[p] == name[n]:
			p++
			n++
		case star >= 0:
			resume++
			p, n = star+1, resume
		default:
			return false
		}
	}
	return strings.Trim(pattern[p:], "*") == ""
}

// Validate rejects patterns that could never match the way their author
// expects: empty ones, ones with surrounding blanks or control characters, and
// ones that use shell or regular-expression syntax other than '*'.
func Validate(pattern string) error {
	if pattern == "" {
		return errors.New("pattern is empty")
	}
	if strings.TrimSpace(pattern) != pattern {
		return fmt.Errorf("pattern %q has leading or trailing whitespace", pattern)
	}
	for _, r := range pattern {
		if unicode.IsControl(r) {
			return fmt.Errorf("pattern %q contains a control character", pattern)
		}
		if strings.ContainsRune(`?[]{}\`, r) {
			return fmt.Errorf("pattern %q contains %q; '*' is the only wildcard", pattern, r)
		}
	}
	return nil
}
