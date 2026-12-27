package pricing

import "math"

const (
	// SourceTable says that the table has a rate for everything that was used.
	SourceTable = "table"
	// SourcePartial says that it has none for a part, which the cost lacks.
	SourcePartial = "partial"
	// SourceMissing says that it does not have the model.
	SourceMissing = "missing"
	// SourceCacheHit says that the gateway answered itself and nothing was used.
	SourceCacheHit = "cache_hit"

	LookupHit     = "hit"
	LookupGlobHit = "glob_hit"
	LookupMiss    = "miss"
)

// EstimateRequest says what a request has used, or can use at most. Cached and
// written tokens are among the input tokens, and reasoning tokens among the output
// tokens. The tokens of images and audio are counted apart from both, and cached
// audio is among the input audio.
//
// Images and audio can be given in tokens and in units. They are charged by tokens
// if the model has a rate for them, otherwise by units.
type EstimateRequest struct {
	Model      string // "provider/model"
	Tier       string
	Deployment string

	InputTokens        int
	CachedInputTokens  int
	CacheWrite5mTokens int
	CacheWrite1hTokens int
	OutputTokens       int
	ReasoningTokens    int

	InputImageTokens  int
	OutputImageTokens int
	Images            int // that were made

	InputAudioTokens   int
	CachedAudioTokens  int
	OutputAudioTokens  int
	AudioSeconds       float64 // of input
	OutputAudioSeconds float64

	Characters int // that were spoken

	VideoSeconds    float64
	VideoResolution string // empty for the usual one of the model
	VideoWithAudio  bool

	// AdmissionGroup does not change the cost. Of the estimates of a group that is
	// not empty, a hard budget reserves only the highest.
	AdmissionGroup string
}

// EstimateResult is the cost of a request.
type EstimateResult struct {
	TotalNanos   int64    // in nano-USD: what budgets and records count
	TotalUSD     float64  // the same for people to read
	Source       string   // one of the Source constants
	Unpriced     []string // what the table has no rate for
	Band         string   // of the prompt's length, if the price depends on it
	LookupStatus string   // one of the Lookup constants
}

// Estimate computes what a request costs. It never leaves a part of the usage out
// silently: tokens of a special kind are charged as ordinary ones if the table does
// not say what they cost, and what it has no rate for is reported.
func (c *Catalog) Estimate(req EstimateRequest) EstimateResult {
	entry, status := c.lookup(req.Model)
	if status == LookupMiss {
		return EstimateResult{Source: SourceMissing, LookupStatus: status}
	}
	rates, band := entry.rates(req)
	b := bill{rates: rates, usd: rates[PerCall]}

	b.add("input tokens", measure{
		tokens(req.InputTokens-req.CachedInputTokens-req.CacheWrite5mTokens-req.CacheWrite1hTokens, InputPerMTok),
		tokens(req.CachedInputTokens, CacheReadPerMTok, InputPerMTok),
		tokens(req.CacheWrite5mTokens, CacheWrite5mPerMTok, InputPerMTok),
		tokens(req.CacheWrite1hTokens, CacheWrite1hPerMTok, CacheWrite5mPerMTok, InputPerMTok),
	})
	reasoning := min(req.ReasoningTokens, req.OutputTokens)
	b.add("output tokens", measure{
		tokens(req.OutputTokens-reasoning, OutputPerMTok),
		tokens(reasoning, OutputReasoningPerMTok, OutputPerMTok),
	})
	b.add("input images", measure{tokens(req.InputImageTokens, InputImageTokenPerMTok, InputPerMTok)})
	b.add("images",
		measure{tokens(req.OutputImageTokens, OutputImageTokenPerMTok)},
		measure{units(float64(req.Images), OutputPerImage)})
	cachedAudio := min(req.CachedAudioTokens, req.InputAudioTokens)
	b.add("input audio",
		measure{
			tokens(req.InputAudioTokens-cachedAudio, InputAudioTokenPerMTok),
			tokens(cachedAudio, CachedAudioTokenPerMTok, InputAudioTokenPerMTok),
		},
		measure{units(req.AudioSeconds, InputPerAudioSecond)})
	b.add("output audio",
		measure{tokens(req.OutputAudioTokens, OutputAudioTokenPerMTok)},
		measure{units(req.OutputAudioSeconds, OutputPerAudioSecond)})
	b.add("characters", measure{units(float64(req.Characters), InputPerCharacter)})
	if req.VideoWithAudio {
		b.add("video with audio", measure{units(req.VideoSeconds, OutputPerVideoWithAudio, OutputPerVideoSecond)})
	} else {
		b.add("video", measure{units(req.VideoSeconds, OutputPerVideoSecond)})
	}

	result := EstimateResult{Source: SourceTable, Unpriced: b.unpriced, Band: band, LookupStatus: status}
	if len(b.unpriced) > 0 {
		result.Source = SourcePartial
	}
	result.TotalNanos = nanos(b.usd)
	result.TotalUSD = float64(result.TotalNanos) / nanosPerUSD
	return result
}

type bill struct {
	rates    Rates
	usd      float64
	unpriced []string
}

// measure is one way to say how much of something was used. Its lines add up.
type measure []line

// line is an amount and the rates that it can be charged at, the best one first.
type line struct {
	amount float64
	rates  []string
}

func tokens(count int, rates ...string) line { return line{float64(count) / 1e6, rates} }

func units(count float64, rates ...string) line { return line{count, rates} }

// add charges something by the first measure that has an amount and all its rates.
func (b *bill) add(name string, measures ...measure) {
	used := false
	for _, lines := range measures {
		usd, measured, priced := b.price(lines)
		if measured && priced {
			b.usd += usd
			return
		}
		used = used || measured
	}
	if used {
		b.unpriced = append(b.unpriced, name)
	}
}

func (b *bill) price(lines measure) (usd float64, measured, priced bool) {
	priced = true
	for _, line := range lines {
		if !(line.amount > 0) {
			continue
		}
		measured = true
		known := false
		for _, name := range line.rates {
			if rate, ok := b.rates[name]; ok {
				usd += line.amount * rate
				known = true
				break
			}
		}
		priced = priced && known
	}
	return usd, measured, priced
}

const nanosPerUSD = 1e9

// nanos is where a cost leaves floating point: budgets and records count in
// integers. A cost beyond their range becomes the largest one.
func nanos(usd float64) int64 {
	rounded := math.Round(usd * nanosPerUSD)
	if !(rounded < math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(rounded)
}
