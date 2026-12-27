package realtime

import (
	"encoding/base64"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

// What one session may use at most, besides one lifetime of audio in each
// direction.
const (
	maxClientEvents    = 100_000
	maxResponses       = 128
	maxInputTextBytes  = 1 << 20
	maxOutputTextBytes = 8 << 20

	// defaultMaxOutputTokens is for models without a limit of their own.
	defaultMaxOutputTokens = 4096

	sampleRateHz        = 16_000
	audioBytesPerSecond = sampleRateHz * 2 // mono, 16 bits
)

// ceiling bounds the cost of a number of answers in one session: each of them
// reads the whole context and writes as much as the model can.
func ceiling(model provider.Model, lifetime time.Duration, responses int, speaks bool) pricing.EstimateRequest {
	context := model.ContextWindow
	if context <= 0 {
		context = maxInputTextBytes
	}
	estimate := endpoint.Estimate(model)
	estimate.InputTokens = times(responses, context)
	estimate.InputAudioTokens = estimate.InputTokens
	estimate.OutputTokens = times(responses, endpoint.MaxOutputTokens(model, 0, defaultMaxOutputTokens))
	estimate.AudioSeconds = lifetime.Seconds()
	if speaks {
		estimate.OutputAudioTokens = estimate.OutputTokens
		estimate.OutputAudioSeconds = lifetime.Seconds() * float64(responses)
	}
	return estimate
}

func times(count, value int) int {
	if count > 0 && value > math.MaxInt/count {
		return math.MaxInt
	}
	return count * value
}

// ledger keeps the account of one session: what it has used of its limits, and
// what it has to pay. Both directions write to it.
type ledger struct {
	model    provider.Model
	prices   pricing.Estimator
	lifetime time.Duration
	metered  bool // the session has a reservation, and pays what the provider reports

	mu        sync.Mutex
	events    int
	inAudio   int64
	inText    int64
	outAudio  int64
	outText   int64
	outTokens int
	requested int             // answers that the client has asked for
	pending   int             // those that the provider has not begun
	responses map[string]bool // by ID: whether the answer is still running
	running   int
	quiet     chan struct{} // while there are such answers: closed when the last one ends
	usage     modality.AudioUsage
	due       int64 // what the usage costs, in nano-USD, less what has been paid
}

// newLedger opens the books of a session. Metered says that it has a reservation
// that was computed from the prices. They can change until the session begins.
func newLedger(model provider.Model, prices pricing.Estimator, lifetime time.Duration, metered bool) *ledger {
	l := &ledger{model: model, prices: prices, lifetime: lifetime, responses: map[string]bool{}}
	l.metered = metered && prices.Estimate(ceiling(model, lifetime, 1, true)).Source == pricing.SourceTable
	return l
}

// receive enters an event from the client, before the provider gets it.
func (l *ledger) receive(event input) *apierror.APIError {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events++
	l.inAudio += decodedBytes(event.audio)
	l.inText += int64(event.text)
	if event.response {
		l.requested++
	}
	if l.events > maxClientEvents || l.requested > maxResponses || l.inAudio > l.maxAudioBytes() || l.inText > maxInputTextBytes {
		return inputLimitExceeded()
	}
	return nil
}

func inputLimitExceeded() *apierror.APIError {
	return apierror.InvalidRequest("session_input_limit_exceeded", "", "The realtime session input limit was exceeded.")
}

// begin records that the provider is about to be asked for an answer, and
// withdraw that it did not get the request.
func (l *ledger) begin()    { l.count(1) }
func (l *ledger) withdraw() { l.count(-1) }

func (l *ledger) count(pending int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pending = max(l.pending+pending, 0)
	l.updateQuiet()
}

// deliver enters an event of the provider, before the client gets it.
func (l *ledger) deliver(event output) *apierror.APIError {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer l.updateQuiet()
	if event.partOfResponse && event.responseID == "" || event.usage != nil && !plausible(*event.usage) {
		return apierror.InvalidResponse("The provider returned an invalid realtime event.")
	}
	l.outAudio += decodedBytes(event.audio)
	l.outText += int64(event.text)
	if event.usage != nil {
		l.charge(*event.usage)
	}
	if event.refused {
		l.pending = max(l.pending-1, 0)
	}
	if event.responseID != "" {
		l.advance(event)
	}
	maxTokens := times(maxResponses, endpoint.MaxOutputTokens(l.model, 0, defaultMaxOutputTokens))
	if len(l.responses) > maxResponses || l.outTokens > maxTokens || l.outAudio > l.maxAudioBytes() || l.outText > maxOutputTextBytes {
		return apierror.NewError(http.StatusBadGateway, "provider_error", "session_output_limit_exceeded", "", "The realtime session output limit was exceeded.")
	}
	return nil
}

// advance updates the answer that the event is part of.
func (l *ledger) advance(event output) {
	running, known := l.responses[event.responseID]
	if !known {
		// Providers that detect the end of a turn also answer unasked.
		l.pending = max(l.pending-1, 0)
		l.running++
		running = true
	}
	if running && event.last {
		l.running--
		running = false
		if event.usage == nil || !counted(*event.usage) {
			l.owe(l.mostExpensive(1))
		}
	}
	l.responses[event.responseID] = running
}

func (l *ledger) updateQuiet() {
	busy := l.pending+l.running > 0
	if busy && l.quiet == nil {
		l.quiet = make(chan struct{})
	}
	if !busy && l.quiet != nil {
		close(l.quiet)
		l.quiet = nil
	}
}

// untilQuiet returns a channel that is closed as soon as the provider has ended
// every answer that it was asked for. It is nil if there is nothing to wait for.
func (l *ledger) untilQuiet() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.quiet
}

func (l *ledger) charge(usage modality.AudioUsage) {
	l.outTokens += usage.OutputTextTokens + usage.OutputAudioTokens

	estimate := endpoint.Estimate(l.model)
	estimate.InputTokens = usage.InputTextTokens
	estimate.CachedInputTokens = usage.CachedTextTokens
	estimate.OutputTokens = usage.OutputTextTokens
	estimate.InputAudioTokens = usage.InputAudioTokens
	estimate.CachedAudioTokens = usage.CachedAudioTokens
	estimate.OutputAudioTokens = usage.OutputAudioTokens
	estimate.AudioSeconds = usage.InputAudioSeconds
	estimate.OutputAudioSeconds = usage.OutputAudioSeconds
	l.owe(l.prices.Estimate(estimate).TotalNanos)

	l.usage.InputTextTokens += usage.InputTextTokens
	l.usage.CachedTextTokens += usage.CachedTextTokens
	l.usage.OutputTextTokens += usage.OutputTextTokens
	l.usage.InputAudioTokens += usage.InputAudioTokens
	l.usage.CachedAudioTokens += usage.CachedAudioTokens
	l.usage.OutputAudioTokens += usage.OutputAudioTokens
	l.usage.TotalTokens += usage.TotalTokens
	l.usage.InputAudioSeconds += usage.InputAudioSeconds
	l.usage.OutputAudioSeconds += usage.OutputAudioSeconds
	if usage.Source != "" {
		l.usage.Source = usage.Source
	}
}

func (l *ledger) owe(nanos int64) {
	l.due = min(l.due, math.MaxInt64-nanos) + nanos
}

// mostExpensive returns the price of answers about which the provider has not
// reported anything.
func (l *ledger) mostExpensive(responses int) int64 {
	return l.prices.Estimate(ceiling(l.model, l.lifetime, responses, true)).TotalNanos
}

// unpaid returns what the session has to pay for the answers so far.
func (l *ledger) unpaid() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.due
}

func (l *ledger) paid(nanos int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.due -= nanos
}

// final returns how much of its reservation a session has to pay at its end. If
// that cannot be computed, a session that got anything to do pays all of it.
func (l *ledger) final(reserved int64) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.metered {
		if l.inAudio > 0 || l.requested > 0 || len(l.responses) > 0 {
			return reserved
		}
		return 0
	}
	due := l.due
	if unfinished := l.pending + l.running; unfinished > 0 {
		cost := l.mostExpensive(unfinished)
		due = min(due, math.MaxInt64-cost) + cost
	}
	return min(due, reserved)
}

// report adds what the session has used to the outcome of the request.
func (l *ledger) report(outcome *middleware.RequestOutcome) {
	l.mu.Lock()
	defer l.mu.Unlock()
	usage := l.usage.Normalized()
	outcome.TokenSource = usage.Source
	outcome.PromptTokens = usage.InputTextTokens
	outcome.CachedInputTokens = usage.CachedTextTokens
	outcome.CompletionTokens = usage.OutputTextTokens
	outcome.TotalTokens = usage.TotalTokens
	outcome.InputAudioTokens = usage.InputAudioTokens
	outcome.CachedAudioTokens = usage.CachedAudioTokens
	outcome.OutputAudioTokens = usage.OutputAudioTokens
	outcome.AudioSeconds = usage.InputAudioSeconds
	outcome.OutputAudioSeconds = usage.OutputAudioSeconds
}

func (l *ledger) maxAudioBytes() int64 {
	return int64(math.Ceil(l.lifetime.Seconds())) * audioBytesPerSecond
}

// decodedBytes returns the length of what a base64 text stands for.
func decodedBytes(text string) int64 {
	return int64(base64.RawStdEncoding.DecodedLen(len(strings.TrimRight(text, "="))))
}

// counted tells the usage of an answer from the lack of it. A provider can also
// report that it charges nothing.
func counted(usage modality.AudioUsage) bool {
	counts := usage
	counts.Source = ""
	return counts != modality.AudioUsage{} || usage.Source == modality.TokenCountSourceProviderReported
}

// plausible refuses counts that would turn into a negative price or overflow.
func plausible(usage modality.AudioUsage) bool {
	const most = 1 << 40
	for _, count := range []int{
		usage.InputTextTokens, usage.CachedTextTokens, usage.OutputTextTokens, usage.InputAudioTokens,
		usage.CachedAudioTokens, usage.OutputAudioTokens, usage.TotalTokens,
	} {
		if count < 0 || count > most {
			return false
		}
	}
	valid := func(seconds float64) bool { return seconds >= 0 && seconds <= most } // false for NaN
	return valid(usage.InputAudioSeconds) && valid(usage.OutputAudioSeconds)
}
