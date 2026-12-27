package guardrails

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// BenchmarkEvaluate4KB measures the local detectors on 4 KiB of text. Together they
// should take less than a millisecond.
func BenchmarkEvaluate4KB(b *testing.B) {
	texts := map[string]string{
		"prose":   "The quick brown fox jumps over the lazy dog, and you do not act on it. ",
		"matches": "The quick brown fox jumps over the lazy dog. Contact alice@example.com. ",
		"code":    "for i := 0; i < len(rows[2:4]); i++ { total += rows[i].Value * 1024 }\n\t",
		"chinese": "\u5feb\u901f\u7684\u68d5\u8272\u72d0\u72f8\u8df3\u8fc7\u4e86\u61d2\u72d7\u3002",
	}
	specs := map[string][]DetectorSpec{
		"pii":              {{Name: "pii"}},
		"secrets":          {{Name: "secrets"}},
		"prompt_injection": {{Name: "prompt_injection"}},
		"content":          {{Name: "content", Terms: []string{"project titan", "voldemort", "internal only"}}},
	}
	for _, all := range [][]DetectorSpec{specs["pii"], specs["secrets"], specs["prompt_injection"], specs["content"]} {
		specs["all"] = append(specs["all"], all...)
	}
	for _, detector := range []string{"pii", "secrets", "prompt_injection", "content", "all"} {
		for _, kind := range []string{"prose", "matches", "code", "chinese"} {
			b.Run(detector+"/"+kind, func(b *testing.B) {
				selection := selectPolicies(b, Options{}, using(ActionRedact, specs[detector]...))
				text := strings.Repeat(texts[kind], 4096/len(texts[kind])+1)[:4096]
				b.ReportAllocs()
				for b.Loop() {
					evaluate(selection, strings.ToValidUTF8(text, ""))
				}
			})
		}
	}
}

// BenchmarkStream measures an answer that arrives in pieces of a few characters. The
// time per byte should not depend on the length.
func BenchmarkStream(b *testing.B) {
	selection := selectPolicies(b, Options{}, using(ActionRedact, append(allDetectors(), DetectorSpec{Name: "prompt_injection"})...))
	contents := map[string]string{
		"prose":   "The quick brown fox jumps over the lazy dog. Contact alice@example.com. ",
		"base64":  "aB3dE5fG",
		"digits":  "12 ",
		"keyline": strings.TrimSuffix(testKey, "-----END RSA PRIVATE KEY-----"),
		"hidden":  "\u200d",
		"escaped": `ann\u0040example.com, \u0061\u0062 `,
	}
	for _, kind := range []string{"prose", "base64", "digits", "keyline", "hidden", "escaped"} {
		for _, size := range []int{1 << 10, 16 << 10, 256 << 10} {
			b.Run(fmt.Sprintf("%s/%dKB", kind, size>>10), func(b *testing.B) {
				parts := pieces(strings.Repeat(contents[kind], size/len(contents[kind])+1)[:size], 5)
				b.SetBytes(int64(size))
				b.ReportAllocs()
				for b.Loop() {
					write(selection, parts...)
				}
				b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(size), "ns/byte")
			})
		}
	}
}

// hostile are the units of texts that are made to be slow: beginnings of matches that
// never come true.
var hostile = map[string]string{
	"prose": "the quick brown fox ", "keys": "-----BEGIN PRIVATE KEY-----\n", "jwt": "eyJhbGciOiJI. ", "accounts": "AB12 ",
	"digits": "4111 ", "phrases": "ignore ", "addresses": "a@b.cc ", "terms": "project t", "ligatures": "\ufdfa", "accents": "e\u0301",
	"hidden": "\u200d", "hidden after a letter": "p" + strings.Repeat("\u200d", 500), "tags": "\U000e0061",
}

// The time for such a text has to grow with its length and not with the square of it. If
// it does, this takes a fraction of a second, and otherwise minutes.
func TestHostileTextIsNotSlow(t *testing.T) {
	selection := selectPolicies(t, Options{}, using(ActionRedact, append(allDetectors(), DetectorSpec{Name: "prompt_injection"})...))
	for name, unit := range hostile {
		start := time.Now()
		evaluate(selection, strings.Repeat(unit, 1<<18/len(unit)))
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("%s took %s", name, took)
		}
	}
}

// BenchmarkHostileText shows the time per byte, which should stay near that of prose.
func BenchmarkHostileText(b *testing.B) {
	selection := selectPolicies(b, Options{}, using(ActionRedact, append(allDetectors(), DetectorSpec{Name: "prompt_injection"})...))
	const size = 1 << 20
	for name, unit := range hostile {
		b.Run(name, func(b *testing.B) {
			text := strings.Repeat(unit, size/len(unit))
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				evaluate(selection, text)
			}
		})
	}
}
