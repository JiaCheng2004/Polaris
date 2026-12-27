package guardrails

import (
	"regexp"
	"strings"
)

const (
	keyBegin = "-----BEGIN "
	keyEnd   = "-----END "
	keyDash  = "-----"

	// maxKeyBlock is how far after its BEGIN line the END line of a key is looked
	// for. An RSA key of 16384 bits takes about 12 KiB.
	maxKeyBlock = 16 << 10
	// maxKeyLabel keeps a BEGIN line within the text that a stream holds back.
	maxKeyLabel = 40
)

// findPrivateKeys finds private keys in PEM and PGP armour. A key reaches to its
// END line. If there is none, because the text was cut off, it reaches to the end
// of the key material.
func findPrivateKeys(text string, from int, open bool, found *collector) {
	for i := from; ; {
		n := strings.Index(text[i:], keyBegin)
		if n < 0 {
			return
		}
		start := i + n
		i = start + len(keyBegin)
		if body := keyLine(text, i); body > 0 {
			i = privateKeyEnd(text, start, body, open)
			found.add(start, i)
		}
	}
}

// serviceAccountKey matches what precedes the key in a Google service account
// file. The file may itself be quoted inside a JSON string.
var serviceAccountKey = regexp.MustCompile(`"private_key\\*"\s*:\s*\\*"$`)

// findServiceAccountKeys finds the private key of a Google service account.
func findServiceAccountKeys(text string, from int, open bool, found *collector) {
	keys := *found
	keys.hits = nil
	findPrivateKeys(text, from, open, &keys)
	for _, key := range keys.hits {
		if before := text[max(0, key.start-contextLength):key.start]; serviceAccountKey.MatchString(before) {
			found.add(key.start, key.end)
		}
	}
}

// keyLine returns the end of a BEGIN or END line whose label starts at i, or 0 if
// it does not belong to a private key.
func keyLine(text string, i int) int {
	label, _, ok := strings.Cut(text[i:min(len(text), i+maxKeyLabel+len(keyDash))], keyDash)
	if !ok || !strings.HasSuffix(strings.TrimSuffix(label, " BLOCK"), "PRIVATE KEY") {
		return 0
	}
	return i + len(label) + len(keyDash)
}

// privateKeyEnd returns the end of the key that begins at start and whose first
// line ends at body.
func privateKeyEnd(text string, start, body int, open bool) int {
	block := text[:min(len(text), start+maxKeyBlock)]
	for i := body; ; i++ {
		n := strings.Index(block[i:], keyDash)
		if n < 0 {
			break
		}
		i += n
		if strings.HasPrefix(block[i:], keyEnd) {
			if end := keyLine(block, i+len(keyEnd)); end > 0 {
				return end
			}
		}
		// A key cannot contain another one. Without this check, many BEGIN lines in
		// a row would each search the same text again.
		if strings.HasPrefix(block[i:], keyBegin) && keyLine(block, i+len(keyBegin)) > 0 {
			return keyMaterialEnd(text[:i], body)
		}
	}
	if open && len(text) < start+maxKeyBlock {
		return len(text)
	}
	return keyMaterialEnd(text, body)
}

// keyLineEnds are the characters that can follow the last line of a key: a line
// break, also written as an escape sequence, or the end of a quoted string.
const keyLineEnds = "\r\n\\\"'`"

// keyHeader matches the header lines that may come before the key material.
var keyHeader = regexp.MustCompile(`^(?:Proc-Type|DEK-Info|Version|Comment|Hash|Charset|MessageID): [^\r\n\\]*`)

// keyMaterialEnd returns the end of the lines of key material that follow end.
func keyMaterialEnd(text string, end int) int {
	const minLine = 16 // a shorter line can only be the last one
	for body := end; ; {
		line := skipLineBreak(text, end)
		stop := base64Chars.run(text, line)
		if stop-line >= minLine {
			end = stop
			continue
		}
		if header := keyHeader.FindString(text[line:]); header != "" {
			end = line + len(header)
			continue
		}
		if end > body && stop > line && (stop == len(text) || strings.IndexByte(keyLineEnds, text[stop]) >= 0) {
			return stop
		}
		return end
	}
}

// skipLineBreak skips what separates two lines of a key: white space, line breaks
// that are written as escape sequences, and quotes or other punctuation around
// the lines, as in source code.
func skipLineBreak(text string, i int) int {
	const maxGap = 32
	for limit := min(len(text), i+maxGap); i < limit; i++ {
		if followsEscape(text, i+1) {
			continue
		}
		if alnumChars[text[i]] || text[i] >= 0x80 {
			break
		}
	}
	return i
}
