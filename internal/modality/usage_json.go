package modality

import "encoding/json"

func (u *Usage) UnmarshalJSON(data []byte) error {
	type usageAlias Usage
	var raw struct {
		usageAlias
		PromptTokensDetails *struct {
			CachedTokens int `json:"cached_tokens"`
			// OpenAI and OpenRouter report writes with the shorter of two lifetimes here.
			CacheWriteTokens int `json:"cache_write_tokens"`
		} `json:"prompt_tokens_details"`
		CompletionTokensDetails *struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
		// Some models at Together have it here instead of in the details.
		CachedTokens         int `json:"cached_tokens"`
		PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*u = Usage(raw.usageAlias)
	if raw.PromptTokensDetails != nil {
		u.CachedInputTokens = raw.PromptTokensDetails.CachedTokens
		if raw.PromptTokensDetails.CacheWriteTokens != 0 {
			u.CacheWrite5mTokens = raw.PromptTokensDetails.CacheWriteTokens
		}
	}
	if raw.CompletionTokensDetails != nil {
		u.ReasoningTokens = raw.CompletionTokensDetails.ReasoningTokens
	}
	if u.CachedInputTokens == 0 {
		u.CachedInputTokens = raw.CachedTokens
	}
	if raw.PromptCacheHitTokens > 0 {
		u.CachedInputTokens = raw.PromptCacheHitTokens
	}
	return nil
}
