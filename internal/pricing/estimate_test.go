package pricing

import (
	"math"
	"slices"
	"testing"
)

func TestEstimate(t *testing.T) {
	catalog := newCatalog(map[string]Entry{
		"test/chat": {Pricing: Rates{
			InputPerMTok: 2, CacheReadPerMTok: 0.5, CacheWrite5mPerMTok: 2.5, CacheWrite1hPerMTok: 4, OutputPerMTok: 8, OutputReasoningPerMTok: 10,
		}},
		"test/plain":      {Pricing: Rates{InputPerMTok: 2, OutputPerMTok: 8}},
		"test/embeddings": {Pricing: Rates{InputPerMTok: 2}},
		"test/images":     {Pricing: Rates{OutputPerImage: 0.04}},
		"test/tokens":     {Pricing: Rates{InputPerMTok: 5, InputImageTokenPerMTok: 8, OutputImageTokenPerMTok: 30, OutputPerImage: 0.04}},
		"test/speech":     {Pricing: Rates{InputPerCharacter: 0.000015}},
		"test/seconds":    {Pricing: Rates{InputPerAudioSecond: 0.0001, OutputPerAudioSecond: 0.0004}},
		"test/realtime": {Pricing: Rates{
			InputPerMTok: 4, CacheReadPerMTok: 0.4, OutputPerMTok: 24,
			InputAudioTokenPerMTok: 32, CachedAudioTokenPerMTok: 0.5, OutputAudioTokenPerMTok: 64, InputPerAudioSecond: 1,
		}},
		"test/audio-tokens": {Pricing: Rates{InputAudioTokenPerMTok: 32}},
		"test/video":        {Pricing: Rates{OutputPerVideoSecond: 0.35}},
		"test/film": {
			Pricing:     Rates{OutputPerVideoSecond: 0.2, OutputPerVideoWithAudio: 0.4},
			Resolutions: map[string]Rates{"4k": {OutputPerVideoSecond: 0.4, OutputPerVideoWithAudio: 0.6}, "480p": {Multiplier: 0.5}},
			Tiers:       map[string]Rates{"flex": {Multiplier: 0.5}},
		},
		"test/thoughts": {Pricing: Rates{OutputReasoningPerMTok: 10}},
		"test/calls":    {Pricing: Rates{PerCall: 0.01, InputPerMTok: 1}},
		"test/free":     {Pricing: Rates{InputPerMTok: 0, OutputPerMTok: 0}},
	})
	const million = 1_000_000
	for name, test := range map[string]struct {
		request  EstimateRequest
		usd      float64
		unpriced []string
	}{
		"nothing used":   {EstimateRequest{Model: "test/chat"}, 0, nil},
		"input, output":  {EstimateRequest{Model: "test/chat", InputTokens: million, OutputTokens: million}, 10, nil},
		"cached input":   {EstimateRequest{Model: "test/chat", InputTokens: million, CachedInputTokens: 400_000}, 1.2 + 0.2, nil},
		"written cache":  {EstimateRequest{Model: "test/chat", InputTokens: million, CacheWrite5mTokens: 200_000, CacheWrite1hTokens: 300_000}, 1 + 0.5 + 1.2, nil},
		"reasoning":      {EstimateRequest{Model: "test/chat", OutputTokens: million, ReasoningTokens: 250_000}, 6 + 2.5, nil},
		"only reasoning": {EstimateRequest{Model: "test/chat", OutputTokens: million, ReasoningTokens: 2 * million}, 10, nil},

		"no rate for cached tokens":    {EstimateRequest{Model: "test/plain", InputTokens: million, CachedInputTokens: 400_000}, 2, nil},
		"no rate for written tokens":   {EstimateRequest{Model: "test/plain", InputTokens: million, CacheWrite5mTokens: 1, CacheWrite1hTokens: 2}, 2, nil},
		"no rate for reasoning":        {EstimateRequest{Model: "test/plain", OutputTokens: million, ReasoningTokens: 400_000}, 8, nil},
		"no rate for images read":      {EstimateRequest{Model: "test/plain", InputImageTokens: million}, 2, nil},
		"no rate for output":           {EstimateRequest{Model: "test/embeddings", InputTokens: million, OutputTokens: 1}, 2, []string{"output tokens"}},
		"no rate for a part of it":     {EstimateRequest{Model: "test/thoughts", OutputTokens: million, ReasoningTokens: 400_000}, 0, []string{"output tokens"}},
		"no rate for audio":            {EstimateRequest{Model: "test/plain", InputTokens: million, InputAudioTokens: 1, OutputAudioSeconds: 1}, 2, []string{"input audio", "output audio"}},
		"no rate for a written image":  {EstimateRequest{Model: "test/plain", OutputImageTokens: 1, Images: 1}, 0, []string{"images"}},
		"no rate for speech and video": {EstimateRequest{Model: "test/plain", Characters: 1, VideoSeconds: 1}, 0, []string{"characters", "video"}},
		"free":                         {EstimateRequest{Model: "test/free", InputTokens: million, CachedInputTokens: 5, OutputTokens: million, ReasoningTokens: 7}, 0, nil},

		"images by number":                {EstimateRequest{Model: "test/images", Images: 3}, 0.12, nil},
		"images by number, not tokens":    {EstimateRequest{Model: "test/images", Images: 3, OutputImageTokens: million}, 0.12, nil},
		"images by tokens, not number":    {EstimateRequest{Model: "test/tokens", InputTokens: million, InputImageTokens: million, OutputImageTokens: 100_000, Images: 3}, 5 + 8 + 3, nil},
		"images whose tokens are unknown": {EstimateRequest{Model: "test/tokens", Images: 3}, 0.12, nil},

		"speech":                {EstimateRequest{Model: "test/speech", Characters: 1000}, 0.015, nil},
		"audio by seconds":      {EstimateRequest{Model: "test/seconds", AudioSeconds: 60, OutputAudioSeconds: 10}, 0.006 + 0.004, nil},
		"seconds, not tokens":   {EstimateRequest{Model: "test/seconds", AudioSeconds: 60, InputAudioTokens: 600, CachedAudioTokens: 100}, 0.006, nil},
		"tokens, not seconds":   {EstimateRequest{Model: "test/realtime", AudioSeconds: 60, InputAudioTokens: million}, 32, nil},
		"tokens are unknown":    {EstimateRequest{Model: "test/realtime", AudioSeconds: 60}, 60, nil},
		"cached audio":          {EstimateRequest{Model: "test/realtime", InputAudioTokens: million, CachedAudioTokens: 400_000}, 19.2 + 0.2, nil},
		"cached audio, no rate": {EstimateRequest{Model: "test/audio-tokens", InputAudioTokens: million, CachedAudioTokens: 400_000}, 32, nil},
		"realtime": {EstimateRequest{
			Model: "test/realtime", InputTokens: 2 * million, CachedInputTokens: million, OutputTokens: million,
			InputAudioTokens: 2 * million, CachedAudioTokens: million, OutputAudioTokens: million,
		}, 4 + 0.4 + 24 + 32 + 0.5 + 64, nil},
		"video":                           {EstimateRequest{Model: "test/video", VideoSeconds: 8}, 2.8, nil},
		"no rate for a video with sound":  {EstimateRequest{Model: "test/video", VideoSeconds: 8, VideoWithAudio: true}, 2.8, nil},
		"no rate for its resolution":      {EstimateRequest{Model: "test/film", VideoSeconds: 10, VideoResolution: "720p"}, 2, nil},
		"video with sound":                {EstimateRequest{Model: "test/film", VideoSeconds: 10, VideoWithAudio: true}, 4, nil},
		"video of a resolution":           {EstimateRequest{Model: "test/film", VideoSeconds: 10, VideoResolution: "4K", VideoWithAudio: true}, 6, nil},
		"resolution with a multiplier":    {EstimateRequest{Model: "test/film", VideoSeconds: 10, VideoResolution: "480p"}, 1, nil},
		"resolution in a service tier":    {EstimateRequest{Model: "test/film", VideoSeconds: 10, VideoResolution: "4k", Tier: "flex"}, 2, nil},
		"video of a model without a rate": {EstimateRequest{Model: "test/plain", VideoSeconds: 10, VideoWithAudio: true}, 0, []string{"video with audio"}},

		"a call":    {EstimateRequest{Model: "test/calls", InputTokens: million}, 1.01, nil},
		"one token": {EstimateRequest{Model: "test/chat", InputTokens: 1}, 0.000002, nil},

		"negative counts":  {EstimateRequest{Model: "test/chat", InputTokens: -5, OutputTokens: -5, ReasoningTokens: -5, AudioSeconds: -1}, 0, nil},
		"more than all":    {EstimateRequest{Model: "test/chat", InputTokens: 1, CachedInputTokens: million}, 0.5, nil},
		"not a number":     {EstimateRequest{Model: "test/video", VideoSeconds: math.NaN()}, 0, nil},
		"never ends":       {EstimateRequest{Model: "test/video", VideoSeconds: math.Inf(1)}, float64(math.MaxInt64) / 1e9, nil},
		"beyond the range": {EstimateRequest{Model: "test/chat", OutputTokens: math.MaxInt}, float64(math.MaxInt64) / 1e9, nil},
	} {
		t.Run(name, func(t *testing.T) {
			result := catalog.Estimate(test.request)
			if math.Abs(result.TotalUSD-test.usd) > 1e-9 {
				t.Errorf("cost = %.10f USD, want %.10f", result.TotalUSD, test.usd)
			}
			if want := float64(result.TotalNanos) / 1e9; result.TotalUSD != want {
				t.Errorf("%d nano-USD are shown as %.10f USD", result.TotalNanos, result.TotalUSD)
			}
			source := SourceTable
			if test.unpriced != nil {
				source = SourcePartial
			}
			if result.Source != source || !slices.Equal(result.Unpriced, test.unpriced) || result.LookupStatus != LookupHit {
				t.Errorf("result = %+v, want source %s without prices for %q", result, source, test.unpriced)
			}
		})
	}
}

func TestEstimateRoundsToNanoUSD(t *testing.T) {
	catalog := newCatalog(map[string]Entry{"test/tiny": {Pricing: Rates{InputPerMTok: 0.0004, OutputPerMTok: 0.0006}}})
	for request, want := range map[EstimateRequest]int64{
		{Model: "test/tiny", InputTokens: 1}:                    0,
		{Model: "test/tiny", OutputTokens: 1}:                   1,
		{Model: "test/tiny", InputTokens: 3}:                    1,
		{Model: "test/tiny", InputTokens: 1, OutputTokens: 1}:   1,
		{Model: "test/tiny", InputTokens: 2, OutputTokens: 2}:   2,
		{Model: "test/tiny", InputTokens: 1e9, OutputTokens: 1}: 400_000_001,
	} {
		if got := catalog.Estimate(request).TotalNanos; got != want {
			t.Errorf("%d input and %d output tokens cost %d nano-USD, want %d", request.InputTokens, request.OutputTokens, got, want)
		}
	}
}

func TestEstimateUsesTheBandOfThePrompt(t *testing.T) {
	bands := func(last int) []Band {
		return []Band{
			{ID: "short", Range: [2]int{0, 1000}, Rates: Rates{InputPerMTok: 1}},
			{Range: [2]int{1000, 5000}, Rates: Rates{InputPerMTok: 2}},
			{ID: "long", Range: [2]int{5000, last}, Rates: Rates{InputPerMTok: 3}},
		}
	}
	catalog := newCatalog(map[string]Entry{
		"test/open":  {TieredPricing: bands(0)},
		"test/ended": {TieredPricing: bands(9000)},
	})
	for _, model := range []string{"test/open", "test/ended"} {
		for tokens, want := range map[int]struct {
			band string
			rate int64
		}{
			0: {"short", 1}, 1: {"short", 1}, 1000: {"short", 1},
			1001: {"1000-5000", 2}, 5000: {"1000-5000", 2},
			5001: {"long", 3}, 9000: {"long", 3}, 9001: {"long", 3}, 1_000_000: {"long", 3},
		} {
			result := catalog.Estimate(EstimateRequest{Model: model, InputTokens: tokens})
			if result.Band != want.band || result.TotalNanos != int64(tokens)*want.rate*1000 {
				t.Errorf("%s with %d tokens = %+v, want band %s at %d USD", model, tokens, result, want.band, want.rate)
			}
		}
	}
}

func TestEstimateForTiersAndDeployments(t *testing.T) {
	catalog := newCatalog(map[string]Entry{"test/model": {
		Pricing: Rates{InputPerMTok: 10, OutputPerMTok: 20, CacheReadPerMTok: 1},
		Tiers: map[string]Rates{
			"batch":    {Multiplier: 0.5},
			"flex":     {Multiplier: 0.5, OutputPerMTok: 11},
			"priority": {InputPerMTok: 30, OutputImageTokenPerMTok: 7},
			"standard": {CacheReadPerMTok: 0},
		},
		Deployments: map[string]Rates{"us": {Multiplier: 1.5}, "gift": {Multiplier: 0}},
	}})
	usage := EstimateRequest{Model: "test/model", InputTokens: 2_000_000, CachedInputTokens: 1_000_000, OutputTokens: 1_000_000}
	for name, test := range map[string]struct {
		tier, deployment string
		usd              float64
	}{
		"base":               {"", "", 31},
		"multiplier":         {"batch", "", 15.5},
		"multiplier, rate":   {"flex", "", 5 + 0.5 + 11},
		"replaced rate":      {"priority", "", 51},
		"free":               {"standard", "", 30},
		"deployment":         {"", "us", 46.5},
		"deployment of tier": {"flex", "us", 24.75},
		"all free":           {"priority", "gift", 0},
		"unknown":            {"none", "none", 31},
	} {
		request := usage
		request.Tier, request.Deployment = test.tier, test.deployment
		if result := catalog.Estimate(request); math.Abs(result.TotalUSD-test.usd) > 1e-9 || result.Source != SourceTable {
			t.Errorf("%s: %+v, want %g USD", name, result, test.usd)
		}
	}
	if result := catalog.Estimate(EstimateRequest{Model: "test/model", Tier: "priority", OutputImageTokens: 1_000_000}); result.TotalUSD != 7 {
		t.Errorf("a rate that only the tier has was not used: %+v", result)
	}
	if result := catalog.Estimate(usage); result.TotalUSD != 31 {
		t.Errorf("an override changed the entry itself: %+v", result)
	}
}

func TestLookup(t *testing.T) {
	entry := func(note string) Entry { return Entry{Notes: note, Pricing: Rates{InputPerMTok: 1}} }
	catalog := newCatalog(map[string]Entry{
		"local/*":             entry("any"),
		"local/llama*":        entry("llama"),
		"local/gemma4":        entry("gemma4"),
		"other/meta/llama-3*": entry("nested"),
	})
	for model, want := range map[string]struct{ note, status string }{
		"local/gemma4":           {"gemma4", LookupHit},
		"local/llama3.3":         {"llama", LookupGlobHit},
		"local/mistral":          {"any", LookupGlobHit},
		"other/meta/llama-3-70b": {"nested", LookupGlobHit},
		"other/meta/llama-2":     {"", LookupMiss},
		"locals/gemma4":          {"", LookupMiss},
		"LOCAL/gemma4":           {"", LookupMiss},
		"":                       {"", LookupMiss},
	} {
		entry, found := catalog.Lookup(model)
		if entry.Notes != want.note || found != (want.status != LookupMiss) {
			t.Errorf("Lookup(%q) = %q, %t, want %q", model, entry.Notes, found, want.note)
		}
		result := catalog.Estimate(EstimateRequest{Model: model, InputTokens: 1_000_000})
		if result.LookupStatus != want.status {
			t.Errorf("Estimate(%q) = %+v, want lookup status %s", model, result, want.status)
		}
		if missing := want.status == LookupMiss; missing != (result.Source == SourceMissing) || missing != (result.TotalNanos == 0) {
			t.Errorf("Estimate(%q) = %+v", model, result)
		}
	}
}
