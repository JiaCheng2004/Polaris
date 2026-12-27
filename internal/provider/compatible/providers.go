// Package compatible lists the providers that Polaris serves entirely through
// OpenAI's wire format.
package compatible

import (
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
)

// Provider is one entry of the list.
type Provider struct {
	openaicompat.Profile
	Embeddings bool // whether its embeddings API is served as well
}

// Providers returns the list. Adding a provider that has no peculiarities takes
// one entry here, besides its configuration and catalog entries.
func Providers() []Provider {
	return []Provider{
		{Slug: "deepseek", Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", Efforts: deepSeekEfforts},
		{Slug: "fireworks", Name: "Fireworks", BaseURL: "https://api.fireworks.ai/inference/v1", Efforts: fireworksEfforts},
		{Slug: "groq", Name: "Groq", BaseURL: "https://api.groq.com/openai/v1", Efforts: groqEfforts},
		{Slug: "mistral", Name: "Mistral", BaseURL: "https://api.mistral.ai/v1", Efforts: mistralEfforts, AdjustRequest: adjustMistralRequest},
		{Slug: "nvidia", Name: "NVIDIA", BaseURL: "https://integrate.api.nvidia.com/v1", Efforts: nvidiaEfforts, Embeddings: true},
		// OpenRouter translates the levels itself.
		{Slug: "openrouter", Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1"},
		{Slug: "together", Name: "Together", BaseURL: "https://api.together.xyz/v1", Efforts: togetherEfforts},
		{Slug: "xai", Name: "xAI", BaseURL: "https://api.grok.com/v1", Efforts: xaiEfforts},
	}
}

var (
	deepSeekEfforts = chattools.Efforts{
		{Levels: []string{"minimal", "low", "medium", "high", "xhigh", "max"}},
	}
	fireworksEfforts = chattools.Efforts{
		{Model: "accounts/fireworks/models/gpt-oss", Levels: []string{"low", "medium", "high"}},
		{Model: "accounts/fireworks/models/minimax-m2", Levels: []string{"low", "medium", "high"}},
		{Levels: []string{"none", "low", "medium", "high", "xhigh", "max"}},
	}
	groqEfforts = chattools.Efforts{
		{Model: "openai/gpt-oss", Levels: []string{"low", "medium", "high"}},
		{Model: "qwen/qwen3.8", Levels: []string{"none", "low", "medium", "high"}},
		{Model: "meta-models/muse-spark", Levels: []string{"low", "medium", "high", "xhigh"}},
		{Levels: []string{"none", "low", "medium", "high", "xhigh"}},
	}
	mistralEfforts = chattools.Efforts{
		{Model: "mistral-large-4", Levels: []string{"low", "medium", "high"}},
		{Model: "mistral-medium-3-5", Levels: []string{"none", "high"}},
		{Model: "mistral-small-2603", Levels: []string{"none", "high"}},
		{Model: "zai-glm-5-3", Levels: []string{"low", "high", "max"}},
	}
	nvidiaEfforts = chattools.Efforts{
		{Model: "nvidia/nemotron-3.5-super-vl", Levels: []string{"none", "low", "high"}},
		{Levels: []string{"none", "low", "medium", "high", "max"}},
	}
	togetherEfforts = chattools.Efforts{
		{Levels: []string{"low", "medium", "high", "max"}},
	}
	xaiEfforts = chattools.Efforts{
		{Model: "grok-4.3", Levels: []string{"none", "low", "medium"}},
		{Model: "grok-4.5", Levels: []string{"low", "medium", "high"}},
		{Model: "grok-4.6", Levels: []string{"low", "medium", "high", "xhigh"}},
		{Model: "grok-4.7", Levels: []string{"low", "medium", "high", "xhigh"}},
		{Levels: []string{"none", "low", "medium", "high", "xhigh"}},
	}
)
