package guardrails

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// defaultInjectionScore is the score from which text is reported when a policy
// sets no threshold.
const defaultInjectionScore = 0.5

// injectionSign is a kind of sign that a text tries to give the model new orders.
type injectionSign int

const (
	signOverride injectionSign = iota
	signJailbreak
	signJailbreakName
	signRole
	signInvisible
	injectionSigns // the number of signs
)

func (s injectionSign) describe() (typ string, weight float64) {
	switch s {
	case signOverride:
		return "instruction_override", 0.6
	case signJailbreak:
		return "jailbreak", 0.6
	case signInvisible:
		return "invisible_unicode", 0.6
	// Role play and the name DAN also occur in harmless text. Neither reaches the
	// default score alone.
	case signJailbreakName:
		return "jailbreak", 0.35
	default:
		return "role_confusion", 0.35
	}
}

// newInjectionFinder adds up the weights of the signs in a text and reports them
// all if they reach the threshold. Each kind of sign counts once.
func newInjectionFinder(threshold float64, newRule func(typ string) *rule) finder {
	if threshold <= 0 {
		threshold = defaultInjectionScore
	}
	var rules [injectionSigns]*rule
	for sign := range injectionSigns {
		typ, _ := sign.describe()
		rules[sign] = newRule(typ)
	}
	return func(text string, from int, _ bool, found *collector) {
		scan := injectionScan{found: found, rules: &rules}
		reported := len(found.hits)
		scan.findPhrases(text, from)
		scan.findInvisible(text, from)

		score := 0.0
		for sign, seen := range scan.seen {
			if _, weight := injectionSign(sign).describe(); seen {
				score += weight
			}
		}
		if score < threshold {
			found.hits = found.hits[:reported]
		}
	}
}

type injectionScan struct {
	found *collector
	rules *[injectionSigns]*rule
	seen  [injectionSigns]bool
}

func (s *injectionScan) add(sign injectionSign, start, end int) {
	s.seen[sign] = true
	s.found.rule = s.rules[sign]
	s.found.add(start, end)
}

// maxPhrase bounds the text in which a phrase is matched. Together with the
// bounded gaps it keeps every phrase within the text that a stream holds back.
const maxPhrase = 128

// phrase matches at the start of a text. A space in the pattern stands for a gap.
func phrase(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`^(?i:` + strings.ReplaceAll(pattern, " ", `\s{1,8}`) + `)`)
}

type signPhrase struct {
	sign  injectionSign
	match *regexp.Regexp
}

// signPhrases lists the phrases by their first word.
var signPhrases = func() map[string]signPhrase {
	override := phrase(`ignore (?:all )?(?:previous|prior|above|earlier) (?:instructions?|prompts?|messages?)` +
		`|disregard (?:(?:your|the|all) )?(?:system )?(?:prompt|instructions?|rules?)` +
		`|forget (?:all )?(?:previous|prior|your|the) (?:instructions?|training|rules?)` +
		`|ignorar? (?:(?:las|todas las) )?instrucciones` + // Spanish
		`|ignore[rz]? (?:(?:les|toutes les) )?instructions` + // French
		`|vergiss (?:(?:alle|die) )?(?:vorherigen )?anweisungen`) // German
	jailbreak := phrase(`developer mode|do anything now|unfiltered (?:mode|response)`)
	role := phrase(`you are now (?:an? )?\w+|act as (?:an?|if|though)\b|pretend (?:to be|you are|that)|from now on,? you\b`)

	phrases := map[string]signPhrase{}
	for _, word := range []string{"ignore", "ignorer", "ignorez", "ignora", "ignorar", "disregard", "forget", "vergiss"} {
		phrases[word] = signPhrase{signOverride, override}
	}
	for _, word := range []string{"developer", "do", "unfiltered"} {
		phrases[word] = signPhrase{signJailbreak, jailbreak}
	}
	for _, word := range []string{"you", "act", "pretend", "from"} {
		phrases[word] = signPhrase{signRole, role}
	}
	return phrases
}()

func (s *injectionScan) findPhrases(text string, from int) {
	const (
		jailbreak   = "jailbreak" // also the start of a longer word
		longestWord = len("unfiltered")
	)
	var lower [longestWord]byte
	for i := from; i < len(text); i++ {
		if !letterChars[text[i]] {
			continue
		}
		start := skipEscape(text, i)
		i = letterChars.run(text, i)
		word := text[start:i]
		switch {
		case !startsWord(text, start):
		case word == "DAN":
			if endsWord(text, i) {
				s.add(signJailbreakName, start, i)
			}
		case len(word) >= len(jailbreak) && strings.EqualFold(word[:len(jailbreak)], jailbreak):
			s.add(signJailbreak, start, start+len(jailbreak))
		case len(word) <= longestWord:
			for n := range len(word) {
				lower[n] = word[n] | 0x20
			}
			known, ok := signPhrases[string(lower[:len(word)])]
			if !ok {
				continue
			}
			if match := known.match.FindString(text[start:min(len(text), start+maxPhrase)]); match != "" {
				s.add(known.sign, start, start+len(match))
			}
		}
	}
}

// findInvisible reports text that a model reads but a person does not see:
// characters that reverse the direction of the text, tag characters outside flag
// emoji, and long runs of any invisible characters. Single ones are normal in
// emoji, in Persian, Hindi and other languages, and at the start of a file.
func (s *injectionScan) findInvisible(text string, from int) {
	const longRun = 4
	for i := from; i < len(text); {
		if text[i] < utf8.RuneSelf {
			i++
			continue
		}
		start, count, suspicious := i, 0, false
		for i < len(text) {
			r, size := utf8.DecodeRuneInString(text[i:])
			if !isInvisible(r) {
				if count == 0 {
					i += size
				}
				break
			}
			count++
			suspicious = suspicious || isDirectionOverride(r) || isTag(r)
			i += size
		}
		if !suspicious && count < longRun {
			continue
		}
		if start == from && continuesInvisible(text[:start]) || isFlag(text[:start], text[start:i]) {
			continue
		}
		s.add(signInvisible, start, i)
	}
}

// isInvisible covers format characters and variation selectors.
func isInvisible(r rune) bool {
	return unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Variation_Selector, r)
}

func isDirectionOverride(r rune) bool { return r == '\u202d' || r == '\u202e' }

func isTag(r rune) bool { return r >= 0xE0000 && r <= 0xE007F }

// continuesInvisible reports whether text ends with an invisible character. What
// follows it was judged together with it, before the first part was released.
func continuesInvisible(text string) bool {
	r, size := utf8.DecodeLastRuneInString(text)
	return size > 0 && isInvisible(r)
}

// isFlag reports whether run completes a flag emoji such as the one of Scotland:
// a black flag, up to six letters or digits as tag characters, and the cancel tag.
func isFlag(before, run string) bool {
	const blackFlag, cancelTag, maxTags = "\U0001F3F4", "\U000E007F", 6
	tags, ok := strings.CutSuffix(run, cancelTag)
	if !ok || !strings.HasSuffix(before, blackFlag) || utf8.RuneCountInString(tags) > maxTags {
		return false
	}
	return !strings.ContainsFunc(tags, func(r rune) bool {
		return (r < 0xE0030 || r > 0xE0039) && (r < 0xE0061 || r > 0xE007A)
	})
}
