package guardrails

import (
	"net/netip"
	"strings"
	"unicode/utf8"
)

var piiTypes = []localType{
	{name: "email", find: findEmails},
	{name: "phone", find: findPhones},
	{name: "ssn", find: findSSNs},
	{name: "credit_card", find: findCards},
	{name: "iban", find: findIBANs},
	{name: "ipv4", find: findIPv4},
	{name: "ipv6", find: findIPv6},
}

var (
	emailNameChars   = charsOf(letters + digits + "._%+-")
	emailDomainChars = charsOf(letters + digits + ".-")
)

// findEmails finds addresses of the form name@host.tld.
func findEmails(text string, from int, open bool, found *collector) {
	const maxName = 64 // RFC 5321
	first := from      // where the name of the next address can start
	for i := from; ; {
		n := strings.IndexByte(text[i:], '@')
		if n < 0 {
			return
		}
		at := i + n
		i = at + 1
		start := skipEscape(text, emailNameChars.runBack(text, at, max(first, at-maxName)))
		if start >= at {
			continue
		}
		end := emailDomainChars.run(text, i)
		if !open || end < len(text) {
			end = domainEnd(text[:end], i)
		}
		if end > 0 {
			found.add(start, end)
			first, i = end, end
		}
	}
}

// domainEnd returns the end of the domain name in text[start:], which ends with
// a dot and at least two letters, or 0.
func domainEnd(text string, start int) int {
	for {
		dot := strings.LastIndexByte(text[start:], '.')
		if dot <= 0 {
			return 0
		}
		dot += start
		if end := letterChars.run(text, dot+1); end-dot > 2 {
			return end
		}
		text = text[:dot]
	}
}

const (
	minPhoneDigits = 8
	maxPhoneDigits = 15
	maxCountryCode = 3
)

// findPhones finds international numbers: a plus sign and 8 to 15 digits, written
// together or in groups after the country code. Without the plus sign a phone
// number cannot be told from other numbers.
func findPhones(text string, from int, _ bool, found *collector) {
	for i := from; ; i++ {
		n := strings.IndexByte(text[i:], '+')
		if n < 0 {
			return
		}
		i += n
		if i+1 == len(text) || !digitChars[text[i+1]] || text[i+1] == '0' {
			continue
		}
		start, end := i, 0
		group := digitChars.run(text, start+1)
		count := group - start - 1
		if count >= minPhoneDigits && count <= maxPhoneDigits {
			end = group
		} else if count <= maxCountryCode {
			end = groupedPhoneEnd(text, group, count)
		}
		if end > 0 {
			found.add(start, end)
			i = end - 1
		}
	}
}

// groupedPhoneEnd returns the end of the longest number whose country code, of
// count digits, ends at i, or 0.
func groupedPhoneEnd(text string, i, count int) int {
	end := 0
	for {
		next := nextPhoneGroup(text, i)
		if next == 0 {
			return end
		}
		i = digitChars.run(text, next)
		if count += i - next; count > maxPhoneDigits {
			return end
		}
		if count >= minPhoneDigits {
			end = i
		}
	}
}

// nextPhoneGroup returns the start of the next group of digits after at most two
// separators, or 0.
func nextPhoneGroup(text string, i int) int {
	for range 2 {
		size := digitSeparator(text, i)
		if size == 0 && i < len(text) && (text[i] == '(' || text[i] == ')') {
			size = 1
		}
		if size == 0 {
			return 0
		}
		if i += size; i < len(text) && digitChars[text[i]] {
			return i
		}
	}
	return 0
}

// digitSeparator returns the size of the space or hyphen, breaking or not, at i
// that may separate two groups of digits, or 0.
func digitSeparator(text string, i int) int {
	if size := hyphen(text, i); size > 0 {
		return size
	}
	switch r, size := utf8.DecodeRuneInString(text[i:]); r {
	case ' ', '\u00a0', '\u2007', '\u202f':
		return size
	}
	return 0
}

// hyphen returns the size of the hyphen at i, or 0. Models like to write those that do
// not break.
func hyphen(text string, i int) int {
	switch r, size := utf8.DecodeRuneInString(text[i:]); r {
	case '-', '\u2010', '\u2011':
		return size
	}
	return 0
}

// findSSNs finds United States social security numbers written as 123-45-6789.
func findSSNs(text string, from int, _ bool, found *collector) {
	for i := from; i < len(text); i++ {
		if !digitChars[text[i]] {
			continue
		}
		if end := ssnEnd(text, i); end > 0 {
			found.add(i, end)
		}
		i = digitChars.run(text, i)
	}
}

// ssnEnd returns the end of the number that starts at i, or 0.
func ssnEnd(text string, i int) int {
	if !startsWord(text, i) {
		return 0
	}
	for group, length := range [...]int{3, 2, 4} {
		if group > 0 {
			size := hyphen(text, i)
			if size == 0 {
				return 0
			}
			i += size
		}
		if digitChars.run(text, i) != i+length {
			return 0
		}
		i += length
	}
	if !endsWord(text, i) {
		return 0
	}
	return i
}

const (
	minCardDigits = 13
	maxCardDigits = 19
	minCardGroup  = 4
)

// findCards finds payment card numbers with a valid check digit. A number is
// written together or in groups of four or more digits, of which the last can be
// shorter. The longest valid number that starts at a group is reported, so that a
// security code or an expiry date after the number does not hide it.
func findCards(text string, from int, _ bool, found *collector) {
	i := from
	if i > 0 && i < len(text) && digitChars[text[i-1]] {
		i = digitChars.run(text, i)
	}
	for ; i < len(text); i++ {
		if !digitChars[text[i]] {
			continue
		}
		if end := cardEnd(text, i); end > 0 {
			found.add(i, end)
			i = end
		} else {
			i = digitChars.run(text, i)
		}
	}
}

// cardEnd returns the end of the card number that starts at start, or 0.
func cardEnd(text string, start int) int {
	var number [maxCardDigits]byte
	count, end := 0, 0
	for i := start; ; {
		group := digitChars.run(text, i)
		if count+group-i > maxCardDigits {
			return end
		}
		count += copy(number[count:], text[i:group])
		if isCardNumber(number[:count]) {
			end = group
		}
		next := group + digitSeparator(text, group)
		if group-i < minCardGroup || next == group || next == len(text) || !digitChars[text[next]] {
			return end
		}
		i = next
	}
}

func isCardNumber(number []byte) bool {
	return len(number) >= minCardDigits && isIssued(number) && luhnValid(number)
}

// isIssued reports whether card numbers with this prefix and length exist. One in
// ten random numbers passes the check digit alone, among them time stamps in
// milliseconds.
func isIssued(number []byte) bool {
	prefix, length := int(number[0]-'0')*10+int(number[1]-'0'), len(number)
	switch {
	case prefix == 34 || prefix == 37: // American Express
		return length == 15
	case prefix/10 == 3: // Diners Club, JCB
		return length == 14 || length >= 16
	case prefix/10 == 4: // Visa
		return length == 13 || length >= 16
	case prefix/10 == 5, prefix/10 == 6, // Mastercard, Maestro, Discover, UnionPay
		prefix >= 22 && prefix <= 27, // Mastercard, Mir
		prefix == 81, prefix == 82:   // UnionPay, RuPay
		return length >= 16
	}
	return false
}

func luhnValid(number []byte) bool {
	sum := 0
	for i := range number {
		digit := int(number[len(number)-1-i] - '0')
		if i%2 == 1 {
			if digit *= 2; digit > 9 {
				digit -= 9
			}
		}
		sum += digit
	}
	return sum%10 == 0
}

var ibanChars = charsOf(upper + digits)

// findIBANs finds international bank account numbers with valid check digits,
// written together or in groups of four.
func findIBANs(text string, from int, _ bool, found *collector) {
	for i := from; i < len(text); i++ {
		if !ibanChars[text[i]] {
			continue
		}
		end := 0
		if startsWord(text, i) {
			end = ibanEnd(text, i)
		}
		if end > 0 {
			found.add(i, end)
			i = end
		} else {
			i = ibanChars.run(text, i)
		}
	}
}

// ibanEnd returns the end of the longest valid account number that starts at
// start, or 0.
func ibanEnd(text string, start int) int {
	const (
		minLength, maxLength = 15, 34
		groupLength          = 4
	)
	if len(text)-start < minLength || !letterChars[text[start]] || !letterChars[text[start+1]] ||
		!digitChars[text[start+2]] || !digitChars[text[start+3]] {
		return 0
	}
	var number [maxLength]byte
	count, end := 0, 0
	for i := start; ; {
		group := ibanChars.run(text, i)
		if count+group-i > maxLength || !endsWord(text, group) {
			return end
		}
		count += copy(number[count:], text[i:group])
		if count >= minLength && ibanValid(number[:count]) {
			end = group
		}
		next := group + digitSeparator(text, group)
		if group-i != groupLength || next == group || next == len(text) {
			return end
		}
		i = next
	}
}

// ibanValid checks the number modulo 97 after moving its first four characters to
// the end and replacing letters by numbers, as ISO 13616 requires.
func ibanValid(number []byte) bool {
	remainder := 0
	for i := range number {
		switch c := number[(i+4)%len(number)]; {
		case digitChars[c]:
			remainder = (remainder*10 + int(c-'0')) % 97
		default:
			remainder = (remainder*100 + int(c-'A') + 10) % 97
		}
	}
	return remainder == 1
}

// findIPv4 finds addresses with four parts. A longer row of numbers and dots, such
// as a section number, is not an address.
func findIPv4(text string, from int, _ bool, found *collector) {
	dotted := func(i int) bool { // a dot and a digit follow
		return i+1 < len(text) && text[i] == '.' && digitChars[text[i+1]]
	}
	for i := from; i < len(text); i++ {
		if !digitChars[text[i]] {
			continue
		}
		start, parts, valid := i, 1, startsWord(text, i)
		i = digitChars.run(text, i)
		valid = valid && isByte(text[start:i])
		for dotted(i) {
			next := digitChars.run(text, i+1)
			valid = valid && isByte(text[i+1:next])
			parts++
			i = next
		}
		if valid && parts == 4 && endsWord(text, i) {
			found.add(start, i)
		}
	}
}

// isByte reports whether the digits are a number from 0 to 255.
func isByte(digits string) bool {
	return len(digits) < 3 || len(digits) == 3 && digits <= "255"
}

var ipv6Chars = charsOf("0123456789abcdefABCDEF:.")

// findIPv6 finds addresses. Text that is a valid address but more likely source
// code is left alone: names without a decimal digit (a::b) and slices of plain
// numbers (1::2).
func findIPv6(text string, from int, _ bool, found *collector) {
	const maxLength = 45
	for i := from; ; {
		n := strings.IndexByte(text[i:], ':')
		if n < 0 {
			return
		}
		colon := i + n
		start := ipv6Chars.runBack(text, colon, i)
		i = ipv6Chars.run(text, colon)
		address := strings.TrimRight(text[start:i], ".")
		if strings.HasPrefix(address, ":") && !strings.HasPrefix(address, "::") {
			start, address = start+1, address[1:]
		}
		if strings.HasSuffix(address, ":") && !strings.HasSuffix(address, "::") {
			address = address[:len(address)-1]
		}
		if len(address) > maxLength || !startsWord(text, start) || !endsWord(text, i) ||
			!strings.ContainsAny(address, digits) ||
			strings.Count(address, ":") < 3 && !strings.ContainsAny(address, "abcdefABCDEF") {
			continue
		}
		if parsed, err := netip.ParseAddr(address); err == nil && parsed.Is6() {
			found.add(start, start+len(address))
		}
	}
}
