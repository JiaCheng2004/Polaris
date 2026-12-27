package guardrails

import (
	"math"
	"strings"
)

var secretTypes = []localType{
	{name: "aws_access_key", find: findAWSKeys},
	{name: "github_pat", find: prefixed(wordChars, 20, "ghp_", "github_pat_")},
	{name: "slack_token", find: prefixed(charsOf(letters+digits+"-"), 10, "xoxb-", "xoxa-", "xoxp-", "xoxr-", "xoxs-")},
	{name: "openai_api_key", find: findOpenAIKeys},
	{name: "anthropic_api_key", find: prefixed(base64URLChars, 20, "sk-ant-")},
	{name: "google_api_key", find: prefixed(base64URLChars, 35, "AIza")},
	{name: "jwt", find: findJWTs},
	{name: "gcp_sa", find: findServiceAccountKeys},
	{name: "pem", find: findPrivateKeys},
	{name: "high_entropy", find: findRandomTokens, optIn: true},
}

// nextPrefix returns the start of the first word at or after from that begins
// with prefix, or -1.
func nextPrefix(text string, from int, prefix string) int {
	for {
		n := strings.Index(text[from:], prefix)
		if n < 0 {
			return -1
		}
		if from += n; startsWord(text, from) {
			return from
		}
		from += len(prefix)
	}
}

// prefixed finds tokens that consist of a known prefix and at least length
// characters of body.
func prefixed(body *charSet, length int, prefixes ...string) finder {
	return func(text string, from int, _ bool, found *collector) {
		for _, prefix := range prefixes {
			end := from
			for start := nextPrefix(text, end, prefix); start >= 0; start = nextPrefix(text, end, prefix) {
				end = body.run(text, start+len(prefix))
				if end-start >= len(prefix)+length {
					found.add(start, end)
				}
			}
		}
	}
}

var awsKeyChars = charsOf(upper + digits)

// findAWSKeys finds access key IDs: AKIA or ASIA and exactly 16 characters.
func findAWSKeys(text string, from int, _ bool, found *collector) {
	const length = 20
	for _, prefix := range []string{"AKIA", "ASIA"} {
		end := from
		for start := nextPrefix(text, end, prefix); start >= 0; start = nextPrefix(text, end, prefix) {
			end = awsKeyChars.run(text, start)
			if end-start == length && endsWord(text, end) {
				found.add(start, end)
			}
		}
	}
}

// findOpenAIKeys finds keys that name their kind, such as sk-proj-, and keys that
// start with just sk- if a long run of letters and digits follows. Names such as
// sk-fading-circle-dot-10 are common in style sheets.
func findOpenAIKeys(text string, from int, _ bool, found *collector) {
	const prefix = "sk-"
	end := from
	for start := nextPrefix(text, end, prefix); start >= 0; start = nextPrefix(text, end, prefix) {
		end = base64URLChars.run(text, start)
		if isOpenAIKey(text[start+len(prefix) : end]) {
			found.add(start, end)
		}
	}
}

func isOpenAIKey(body string) bool {
	const length = 20
	if strings.HasPrefix(body, "ant-") {
		return false
	}
	for _, kind := range []string{"proj-", "svcacct-", "admin-"} {
		if rest, ok := strings.CutPrefix(body, kind); ok && len(rest) >= length {
			return true
		}
	}
	for i := 0; i < len(body); i++ {
		end := alnumChars.run(body, i)
		if end-i >= length && strings.ContainsAny(body[i:end], digits) {
			return true
		}
		i = end
	}
	return false
}

// findJWTs finds signed tokens, which have three parts, and encrypted ones, which
// have five. The first part is an encoded JSON object and so begins with eyJ.
func findJWTs(text string, from int, open bool, found *collector) {
	const (
		prefix   = "eyJ"
		minPart  = 6
		maxParts = 5
	)
	end := from
	for start := nextPrefix(text, end, prefix); start >= 0; start = nextPrefix(text, end, prefix) {
		parts := 0
		end = base64URLChars.run(text, start)
		if end-start >= len(prefix)+minPart {
			parts = 1
		}
		for parts > 0 && parts < maxParts && end < len(text) && text[end] == '.' {
			next := base64URLChars.run(text, end+1)
			if next-end-1 < minPart && (!open || next < len(text)) {
				break
			}
			end = next
			parts++
		}
		if parts >= 3 || open && end == len(text) {
			found.add(start, end)
		}
	}
}

var randomTokenChars = charsOf(letters + digits + "+/=_-")

// findRandomTokens finds long strings that look random. It also finds hashes and
// identifiers, which is why a policy must ask for it.
func findRandomTokens(text string, from int, _ bool, found *collector) {
	const (
		length  = 20
		entropy = 4.0 // bits per character
	)
	for i := from; i < len(text); i++ {
		end := randomTokenChars.run(text, i)
		if start := skipEscape(text, i); end-start >= length && shannonEntropy(text[start:end]) >= entropy {
			found.add(start, end)
		}
		i = end
	}
}

// shannonEntropy returns the entropy of s in bits per byte.
func shannonEntropy(s string) float64 {
	var counts [256]int
	for i := range len(s) {
		counts[s[i]]++
	}
	total, entropy := float64(len(s)), 0.0
	for _, count := range counts {
		if count > 0 {
			p := float64(count) / total
			entropy -= p * math.Log2(p)
		}
	}
	return entropy
}
