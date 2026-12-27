package pricing

import (
	"fmt"
	"maps"
	"math"
	"slices"
)

// The names of rates in a price file. Rates per mtok are in USD per million
// tokens, all others in USD per unit.
const (
	InputPerMTok            = "input_per_mtok"
	OutputPerMTok           = "output_per_mtok"
	OutputReasoningPerMTok  = "output_reasoning_per_mtok"
	CacheReadPerMTok        = "cache_read_per_mtok"
	CacheWrite5mPerMTok     = "cache_write_5m_per_mtok"
	CacheWrite1hPerMTok     = "cache_write_1h_per_mtok"
	InputImageTokenPerMTok  = "input_image_token_per_mtok"
	OutputImageTokenPerMTok = "output_image_token_per_mtok"
	InputAudioTokenPerMTok  = "input_audio_token_per_mtok"
	CachedAudioTokenPerMTok = "cached_audio_token_per_mtok"
	OutputAudioTokenPerMTok = "output_audio_token_per_mtok"
	InputPerAudioSecond     = "input_per_audio_second"
	OutputPerAudioSecond    = "output_per_audio_second"
	OutputPerVideoSecond    = "output_per_video_second"
	OutputPerVideoWithAudio = "output_per_video_second_with_audio"
	InputPerCharacter       = "input_per_character"
	OutputPerImage          = "output_per_image"
	PerCall                 = "per_call"

	// Multiplier scales the rates that an override does not set itself.
	Multiplier = "multiplier"
)

// unitOf says by what each rate charges.
var unitOf = map[string]string{
	InputPerMTok:            "token",
	OutputPerMTok:           "token",
	OutputReasoningPerMTok:  "token",
	CacheReadPerMTok:        "token",
	CacheWrite5mPerMTok:     "token",
	CacheWrite1hPerMTok:     "token",
	InputImageTokenPerMTok:  "token",
	OutputImageTokenPerMTok: "token",
	InputAudioTokenPerMTok:  "token",
	CachedAudioTokenPerMTok: "token",
	OutputAudioTokenPerMTok: "token",
	InputPerAudioSecond:     "second",
	OutputPerAudioSecond:    "second",
	OutputPerVideoSecond:    "second",
	OutputPerVideoWithAudio: "second",
	InputPerCharacter:       "character",
	OutputPerImage:          "image",
	PerCall:                 "call",
}

// Rates are prices by name. A rate of zero says that something is free. A rate
// that is absent is unknown.
type Rates map[string]float64

// with returns the rates as an override changes them.
func (r Rates) with(override Rates) Rates {
	factor, scaled := override[Multiplier]
	changed := make(Rates, len(r)+len(override))
	for name, rate := range r {
		if scaled {
			rate *= factor
		}
		changed[name] = rate
	}
	maps.Copy(changed, override)
	delete(changed, Multiplier)
	return changed
}

func (r Rates) validate() error {
	if len(r) == 0 {
		return fmt.Errorf("must name at least one rate")
	}
	for _, name := range slices.Sorted(maps.Keys(r)) {
		if unitOf[name] == "" {
			return fmt.Errorf("%q is not a known rate", name)
		}
		if err := validateRate(name, r[name]); err != nil {
			return err
		}
	}
	return nil
}

// validateOverride is validate for rates that change others.
func (r Rates) validateOverride() error {
	factor, scaled := r[Multiplier]
	if !scaled {
		return r.validate()
	}
	if err := validateRate(Multiplier, factor); err != nil {
		return err
	}
	rates := maps.Clone(r)
	delete(rates, Multiplier)
	if len(rates) == 0 {
		return nil
	}
	return rates.validate()
}

func validateRate(name string, value float64) error {
	if !(value >= 0) || math.IsInf(value, 1) { // refuses NaN, too
		return fmt.Errorf("%s must be a finite number that is not negative", name)
	}
	return nil
}
