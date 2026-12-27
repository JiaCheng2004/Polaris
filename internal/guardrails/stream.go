package guardrails

import (
	"context"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"
)

const (
	// minHoldBack is the least number of characters that a stream holds back. It is
	// more than the longest match with characters outside tokenChars, which are
	// numbers in groups and phrases. Private keys and long terms are handled apart.
	minHoldBack = 64
	// maxTokenRun is the longest run of token characters that is never split.
	maxTokenRun = 8 << 10
	// maxHeld bounds the text that is held back while a match is undecided.
	maxHeld = 1 << 20
	// contextLength is how many characters of released text are kept, because some
	// matches are recognised by what comes before them.
	contextLength = 64
)

// Stream applies a selection to one text that arrives in pieces. It returns text
// as soon as no detector can still object to it, and never a part of a match. A
// nil Stream returns all text at once. A Stream is not safe for concurrent use.
type Stream struct {
	ctx       context.Context
	enforcing *Selection // evaluates text before it is returned
	observing *Selection // evaluates the original text once, at its end
	verdict   Verdict
	spent     time.Duration

	// held is the text that was not returned yet, from offset from on, preceded by the
	// last characters that were. Offset at is its position in the whole text. It is
	// never divided within an escape sequence, which is one character for the detectors.
	held     []byte
	from, at int
	holdBack int // in characters
	// whole says that a remote detector needs all of the text before any of it can
	// be returned.
	whole bool
	// boundary is the last place up to scanned that does not split a token.
	boundary, scanned int
	// undecided is set while a match may still grow. The text is not evaluated again
	// before it has the size retryAt, which grows with the text: looking at every
	// piece would take time quadratic in the length of the match.
	undecided *rule
	retryAt   int

	observed   []byte
	observedAt int
}

// Stream starts the evaluation of a text that arrives in pieces. Context ctx
// applies to the calls of remote detectors.
func (s *Selection) Stream(ctx context.Context) *Stream {
	if s == nil {
		return nil
	}
	var enforcing, observing []*policy
	holdBack := minHoldBack
	for _, p := range s.policies {
		if p.enforces() {
			enforcing = append(enforcing, p)
			holdBack = max(holdBack, p.longest+utf8.UTFMax)
		} else {
			observing = append(observing, p)
		}
	}
	r := &Stream{
		ctx:       ctx,
		enforcing: s.set.selection(s.phase, enforcing),
		observing: s.set.selection(s.phase, observing),
		holdBack:  holdBack,
	}
	r.whole = r.enforcing.asksRemote()
	return r
}

func (s *Selection) asksRemote() bool {
	return s != nil && slices.ContainsFunc(s.policies, func(p *policy) bool { return len(p.remote) > 0 })
}

// Write takes the next piece of the text and returns what can be passed on now.
// After a block it returns nothing more.
func (r *Stream) Write(piece string) (text string, blocked bool) {
	if r == nil {
		return piece, false
	}
	if r.verdict.Blocked() {
		return "", true
	}
	r.observe(piece)
	if r.enforcing == nil {
		return piece, false
	}
	r.held = append(r.held, piece...)
	if r.whole {
		if len(r.held) <= maxRemoteText {
			return "", false
		}
		r.skipRemote()
	}
	if len(r.held)-r.from >= r.retryAt {
		text = r.release(r.releasable(), true)
	}
	if r.undecided != nil && len(r.held)-r.from > maxHeld {
		r.giveUp()
	}
	if r.verdict.Blocked() {
		r.observeLatency()
		return "", true
	}
	return text, false
}

// Flush ends the text and returns the rest of it. Another text can follow: it is
// evaluated on its own, with offsets that continue.
func (r *Stream) Flush() (text string, blocked bool) {
	if r == nil {
		return "", false
	}
	if r.enforcing != nil && !r.verdict.Blocked() {
		if r.whole {
			text = r.evaluateHeld()
		} else {
			text = r.release(len(r.held), false)
		}
	}
	r.observeLatency()
	if r.verdict.Blocked() {
		return "", true
	}
	r.evaluateObserved()
	r.at += len(r.held)
	r.held = r.held[:0]
	r.from, r.boundary, r.scanned, r.retryAt = 0, 0, 0, 0
	r.whole = r.enforcing.asksRemote()
	return text, false
}

// observeLatency reports the time that the evaluations since the last report took
// as one: a stream would otherwise outnumber all other requests in the metric.
func (r *Stream) observeLatency() {
	if r.spent > 0 {
		r.enforcing.set.metrics.ObserveGuardrailLatency(r.spent.Seconds())
		r.spent = 0
	}
}

// Verdict returns what was found so far. It never contains Texts.
func (r *Stream) Verdict() Verdict {
	if r == nil {
		return Verdict{}
	}
	return r.verdict
}

// releasable returns the end of the held text that is far enough from the end of
// it, moved back so that it does not split a token.
func (r *Stream) releasable() int {
	limit, after := len(r.held), rune(0)
	for i := 0; i < r.holdBack && limit > r.from; i++ {
		char, size := lastChar(r.held[:limit])
		limit, after = limit-size, char
	}
	for i := limit; i > r.scanned; {
		char, size := lastChar(r.held[:i])
		if !inToken(char) || !inToken(after) {
			r.boundary = i
			break
		}
		i, after = i-size, char
	}
	r.scanned = max(r.scanned, limit)
	if limit-r.boundary > maxTokenRun {
		return limit
	}
	return r.boundary
}

func inToken(char rune) bool { return char < utf8.RuneSelf && tokenChars[char] }

// release evaluates the held text and returns it up to end, or up to the start of
// a match that reaches further. If open, more text may follow.
func (r *Stream) release(end int, open bool) string {
	if end <= r.from {
		return ""
	}
	start := time.Now()
	defer func() { r.spent += time.Since(start) }()

	text := string(r.held)
	if open {
		text = text[:len(text)-unfinishedEscape(text)]
	}
	inspected := prepare(Content{Text: text})
	hits := inspected.scan(r.enforcing.policies, r.from, open)
	r.undecided, r.retryAt = nil, 0
	for _, hit := range slices.Backward(hits) {
		if hit.start < end && hit.end > end {
			end = hit.start
			if hit.end == len(text) {
				r.undecided = hit.rule
			}
		}
	}
	if end == r.from {
		if r.undecided != nil {
			held := len(r.held) - r.from
			r.retryAt = min(held+held/4+minHoldBack, maxHeld)
		}
		return ""
	}
	result := outcome{selection: r.enforcing}
	result.add(slices.DeleteFunc(hits, func(h hit) bool { return h.start >= end })...)
	r.verdict.add(result.verdict(), r.at)
	released := redact(text[:end], r.from, masked(result.hits))
	r.drop(end)
	return released
}

// drop forgets the held text before end, except for the context.
func (r *Stream) drop(end int) {
	dropped := end
	for i := 0; i < contextLength && dropped > 0; i++ {
		_, size := lastChar(r.held[:dropped])
		dropped -= size
	}
	r.held = append(r.held[:0], r.held[dropped:]...)
	r.at += dropped
	r.from = end - dropped
	r.boundary = max(r.boundary-dropped, r.from)
	r.scanned = max(r.scanned-dropped, r.from)
}

// evaluateHeld evaluates the whole text, remote detectors included.
func (r *Stream) evaluateHeld() string {
	text := string(r.held)
	result := r.enforcing.Evaluate(r.ctx, []Content{{Text: text}})
	r.verdict.add(result, r.at)
	if result.Action == ActionRedact {
		return result.Texts[0]
	}
	return text
}

// skipRemote goes on without the remote detectors, for which the text has become
// too large. Policies that fail closed block.
func (r *Stream) skipRemote() {
	result := outcome{selection: r.enforcing}
	for _, p := range r.enforcing.policies {
		for _, d := range p.remote {
			result.fail(p, d.name, fmt.Sprintf("the text is larger than %d bytes", maxRemoteText))
		}
	}
	r.verdict.add(result.verdict(), 0)
	r.whole = false
}

// giveUp blocks a text in which a match does not end.
func (r *Stream) giveUp() {
	result := outcome{selection: r.enforcing}
	result.refuse(r.undecided, fmt.Sprintf("a match is longer than %d bytes", maxHeld))
	r.verdict.add(result.verdict(), 0)
}

// observe keeps the piece for the policies that only observe. A very long text is
// evaluated in parts, to bound the memory.
func (r *Stream) observe(piece string) {
	if r.observing == nil {
		return
	}
	if len(r.observed)+len(piece) > maxRemoteText {
		r.evaluateObserved()
	}
	r.observed = append(r.observed, piece...)
}

func (r *Stream) evaluateObserved() {
	if len(r.observed) == 0 {
		return
	}
	r.verdict.add(r.observing.Evaluate(r.ctx, []Content{{Text: string(r.observed)}}), r.observedAt)
	r.observedAt += len(r.observed)
	r.observed = r.observed[:0]
}
