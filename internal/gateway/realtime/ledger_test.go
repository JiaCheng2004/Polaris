package realtime

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

func books(metered bool) *ledger {
	return newLedger(provider.Model{ID: audioModel, ContextWindow: 1000, MaxOutputTokens: 100}, oneNano{}, time.Minute, metered)
}

func used(tokens int) *modality.AudioUsage {
	return &modality.AudioUsage{InputTextTokens: tokens, Source: modality.TokenCountSourceProviderReported}
}

// entry is one step of a session: an event of the client or of the provider.
type entry func(t *testing.T, l *ledger)

func asks(t *testing.T, l *ledger) {
	if err := l.receive(input{response: true}); err != nil {
		t.Fatal(err)
	}
	l.begin()
}

func says(event output) entry {
	return func(t *testing.T, l *ledger) {
		if err := l.deliver(event); err != nil {
			t.Fatal(err)
		}
	}
}

func begins(id string) entry { return says(output{partOfResponse: true, responseID: id}) }

func ends(id string, usage *modality.AudioUsage) entry {
	return says(output{responseID: id, last: true, usage: usage})
}

func TestSessionCost(t *testing.T) {
	const all = 1_000_000
	for name, test := range map[string]struct {
		entries  []entry
		reserved int64
		want     int64
	}{
		"nothing happened":        {nil, all, 0},
		"no budget":               {[]entry{asks, begins("a"), ends("a", used(5))}, 0, 0},
		"one answer":              {[]entry{asks, begins("a"), ends("a", used(5))}, all, 5},
		"several answers":         {[]entry{asks, ends("a", used(5)), asks, ends("b", used(6))}, all, 11},
		"unasked answer":          {[]entry{begins("a"), ends("a", used(5))}, all, 5},
		"usage without an answer": {[]entry{says(output{usage: used(3)})}, all, 3},
		"free answer":             {[]entry{asks, ends("a", used(0))}, all, 0},
		"answer without usage":    {[]entry{asks, begins("a"), ends("a", nil)}, all, oneAnswer},
		"usage without counts":    {[]entry{asks, ends("a", &modality.AudioUsage{Source: modality.TokenCountSourceUnavailable})}, all, oneAnswer},
		"usage without a source":  {[]entry{asks, ends("a", &modality.AudioUsage{InputTextTokens: 5})}, all, 5},
		"never confirmed":         {[]entry{asks}, all, oneAnswer},
		"still running":           {[]entry{asks, begins("a"), begins("a")}, all, oneAnswer},
		"running and paid":        {[]entry{asks, ends("a", used(5)), asks, begins("b")}, all, oneAnswer + 5},
		"refused":                 {[]entry{asks, says(output{refused: true})}, all, 0},
		"refused, then answered":  {[]entry{asks, says(output{refused: true}), asks, ends("b", used(4))}, all, 4},
		"not sent":                {[]entry{asks, func(_ *testing.T, l *ledger) { l.withdraw() }}, all, 0},
		"late event":              {[]entry{asks, ends("a", used(5)), says(output{partOfResponse: true, responseID: "a"})}, all, 5},
		"end repeated":            {[]entry{asks, ends("a", used(5)), ends("a", nil)}, all, 5},
		"not more than reserved":  {[]entry{asks, begins("a")}, 100, 100},
	} {
		t.Run(name, func(t *testing.T) {
			l := books(true)
			for _, enter := range test.entries {
				enter(t, l)
			}
			if got := l.final(test.reserved); got != test.want {
				t.Errorf("cost = %d, want %d", got, test.want)
			}
		})
	}
}

// Without prices, or without reports, the reservation is all that is known.
func TestCostOfSessionsWithoutPrices(t *testing.T) {
	for name, test := range map[string]struct {
		entry entry
		want  int64
	}{
		"idle":     {func(*testing.T, *ledger) {}, 0},
		"text":     {func(_ *testing.T, l *ledger) { _ = l.receive(input{text: 3}) }, 0},
		"audio":    {func(_ *testing.T, l *ledger) { _ = l.receive(input{audio: "AAAA"}) }, 500},
		"response": {asks, 500},
		"unasked":  {begins("a"), 500},
	} {
		t.Run(name, func(t *testing.T) {
			l := books(false)
			test.entry(t, l)
			if got := l.final(500); got != test.want {
				t.Errorf("cost = %d, want %d", got, test.want)
			}
		})
	}
	l := newLedger(provider.Model{ID: audioModel}, oneNano{unknown: true}, time.Minute, true)
	asks(t, l)
	if got := l.final(500); got != 500 {
		t.Errorf("the price disappeared, and the session cost %d", got)
	}
}

func TestUnpaid(t *testing.T) {
	l := books(true)
	asks(t, l)
	ends("a", used(5))(t, l)
	if got := l.unpaid(); got != 5 {
		t.Fatalf("unpaid = %d", got)
	}
	l.paid(5)
	asks(t, l)
	ends("b", used(7))(t, l)
	if unpaid, final := l.unpaid(), l.final(1000); unpaid != 7 || final != 7 {
		t.Errorf("unpaid = %d, final = %d", unpaid, final)
	}
}

func TestUntilQuiet(t *testing.T) {
	l := books(true)
	if l.untilQuiet() != nil {
		t.Fatal("a new session waits for an answer")
	}
	asks(t, l)
	asks(t, l)
	quiet := l.untilQuiet()
	ends("a", used(1))(t, l)
	select {
	case <-quiet:
		t.Fatal("one answer is missing")
	default:
	}
	begins("b")(t, l)
	ends("b", nil)(t, l)
	select {
	case <-quiet:
	default:
		t.Fatal("nobody was told that the last answer ended")
	}
	if l.untilQuiet() != nil {
		t.Error("the session still waits")
	}
	l.withdraw() // more often than begun: must not count as a request less
	asks(t, l)
	if l.untilQuiet() == nil {
		t.Error("the session does not wait for the third answer")
	}
}

func TestInputLimits(t *testing.T) {
	second := strings.Repeat("A", 42_668) // 32,001 bytes
	for name, test := range map[string]struct {
		event  input
		before int // events of this kind that are fine
	}{
		"events":    {input{}, maxClientEvents},
		"responses": {input{response: true}, maxResponses},
		"text":      {input{text: 1 << 18}, 4},
		"audio":     {input{audio: second}, 59}, // the session is one minute long
	} {
		t.Run(name, func(t *testing.T) {
			l := books(true)
			for n := range test.before {
				if err := l.receive(test.event); err != nil {
					t.Fatalf("event %d: %v", n+1, err)
				}
			}
			assertError(t, l.receive(test.event), 400, "session_input_limit_exceeded")
		})
	}
}

func TestOutputLimits(t *testing.T) {
	number := 0
	for name, test := range map[string]struct {
		event  func() output
		before int
	}{
		"responses": {func() output {
			number++
			return output{partOfResponse: true, responseID: strings.Repeat("r", number)}
		}, maxResponses},
		"text":   {func() output { return output{text: 1 << 20} }, 8},
		"audio":  {func() output { return output{audio: strings.Repeat("A", 42_668)} }, 59},
		"tokens": {func() output { return output{usage: &modality.AudioUsage{OutputTextTokens: 60, OutputAudioTokens: 40}} }, maxResponses},
	} {
		t.Run(name, func(t *testing.T) {
			l := books(true)
			for n := range test.before {
				if err := l.deliver(test.event()); err != nil {
					t.Fatalf("event %d: %v", n+1, err)
				}
			}
			assertError(t, l.deliver(test.event()), 502, "session_output_limit_exceeded")
		})
	}
}

func TestInvalidOutput(t *testing.T) {
	for name, event := range map[string]output{
		"nameless response": {partOfResponse: true},
		"negative tokens":   {usage: &modality.AudioUsage{CachedTextTokens: -1}},
		"absurd tokens":     {usage: &modality.AudioUsage{TotalTokens: math.MaxInt}},
		"negative seconds":  {usage: &modality.AudioUsage{InputAudioSeconds: -0.1}},
		"no number":         {usage: &modality.AudioUsage{OutputAudioSeconds: math.NaN()}},
		"endless":           {usage: &modality.AudioUsage{OutputAudioSeconds: math.Inf(1)}},
	} {
		t.Run(name, func(t *testing.T) {
			assertError(t, books(true).deliver(event), 502, "provider_invalid_response")
		})
	}
}

func TestReportAddsUsageUp(t *testing.T) {
	l := books(true)
	usage := modality.AudioUsage{
		InputAudioSeconds: 0.5, OutputAudioSeconds: 1.5, InputAudioTokens: 1, OutputAudioTokens: 2, CachedAudioTokens: 3,
		CachedTextTokens: 4, InputTextTokens: 5, OutputTextTokens: 6, TotalTokens: 7, Source: modality.TokenCountSourceProviderReported,
	}
	says(output{usage: &usage})(t, l)
	says(output{usage: &usage})(t, l)
	says(output{usage: &modality.AudioUsage{}})(t, l)

	outcome := middleware.RequestOutcome{Model: audioModel}
	l.report(&outcome)
	want := middleware.RequestOutcome{
		Model: audioModel, AudioSeconds: 1, OutputAudioSeconds: 3, InputAudioTokens: 2, OutputAudioTokens: 4, CachedAudioTokens: 6,
		CachedInputTokens: 8, PromptTokens: 10, CompletionTokens: 12, TotalTokens: 14, TokenSource: modality.TokenCountSourceProviderReported,
	}
	if outcome.TotalTokens != want.TotalTokens || outcome.PromptTokens != want.PromptTokens || outcome.CompletionTokens != want.CompletionTokens ||
		outcome.CachedInputTokens != want.CachedInputTokens || outcome.InputAudioTokens != want.InputAudioTokens ||
		outcome.OutputAudioTokens != want.OutputAudioTokens || outcome.CachedAudioTokens != want.CachedAudioTokens ||
		outcome.AudioSeconds != want.AudioSeconds || outcome.OutputAudioSeconds != want.OutputAudioSeconds ||
		outcome.TokenSource != want.TokenSource || outcome.Model != want.Model {
		t.Errorf("outcome = %+v", outcome)
	}
}

// noting keeps the last request for a price.
type noting struct {
	oneNano
	asked *pricing.EstimateRequest
}

func (n noting) Estimate(request pricing.EstimateRequest) pricing.EstimateResult {
	*n.asked = request
	return n.oneNano.Estimate(request)
}

func TestEverythingUsedHasAPrice(t *testing.T) {
	var asked pricing.EstimateRequest
	model := provider.Model{ID: "m", PricingTier: "tier", PricingDeployment: "deployment"}
	l := newLedger(model, noting{asked: &asked}, time.Minute, true)
	says(output{usage: &modality.AudioUsage{
		InputAudioSeconds: 0.5, OutputAudioSeconds: 1.5, InputAudioTokens: 1, OutputAudioTokens: 2, CachedAudioTokens: 3,
		CachedTextTokens: 4, InputTextTokens: 5, OutputTextTokens: 6, TotalTokens: 11,
	}})(t, l)
	want := pricing.EstimateRequest{
		Model: "m", Tier: "tier", Deployment: "deployment", InputTokens: 5, CachedInputTokens: 4, OutputTokens: 6,
		InputAudioTokens: 1, CachedAudioTokens: 3, OutputAudioTokens: 2, AudioSeconds: 0.5, OutputAudioSeconds: 1.5,
	}
	if !reflect.DeepEqual(asked, want) {
		t.Errorf("priced %+v, want %+v", asked, want)
	}
}

func TestCeiling(t *testing.T) {
	model := provider.Model{ID: "m", PricingTier: "tier", PricingDeployment: "deployment", ContextWindow: 1000, MaxOutputTokens: 100}
	got := ceiling(model, time.Minute, 2, true)
	if got.Model != "m" || got.Tier != "tier" || got.Deployment != "deployment" || got.InputTokens != 2000 || got.InputAudioTokens != 2000 ||
		got.OutputTokens != 200 || got.OutputAudioTokens != 200 || got.AudioSeconds != 60 || got.OutputAudioSeconds != 120 {
		t.Errorf("ceiling = %+v", got)
	}
	if got := ceiling(model, time.Minute, 1, false); got.OutputAudioTokens != 0 || got.OutputAudioSeconds != 0 || got.AudioSeconds != 60 {
		t.Errorf("a transcription speaks: %+v", got)
	}
	if got := ceiling(provider.Model{ContextWindow: math.MaxInt / 2}, time.Minute, 3, true); got.InputTokens != math.MaxInt || got.OutputTokens != 3*defaultMaxOutputTokens {
		t.Errorf("ceiling = %+v", got)
	}
	if got := ceiling(provider.Model{}, time.Minute, 1, true); got.InputTokens != maxInputTextBytes {
		t.Errorf("without a known context window, a response reads %d tokens", got.InputTokens)
	}
}

func TestDecodedBytes(t *testing.T) {
	for text, want := range map[string]int64{"": 0, "AA==": 1, "AAA=": 2, "AAAA": 3, "AAAAAA": 4, "====": 0} {
		if got := decodedBytes(text); got != want {
			t.Errorf("decodedBytes(%q) = %d, want %d", text, got, want)
		}
	}
}
