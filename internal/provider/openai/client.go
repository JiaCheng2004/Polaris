// Package openai implements the adapters for OpenAI's API.
package openai

import (
	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
)

// Client is the connection to OpenAI, for the shared chat and embeddings
// adapters as well as for the ones in this package.
type Client = openaicompat.Client

func NewClient(cfg config.ProviderConfig) *Client {
	return openaicompat.NewClient(openaicompat.Profile{
		Slug:          "openai",
		Name:          "OpenAI",
		BaseURL:       "https://api.openai.com/v1",
		Efforts:       efforts,
		AdjustRequest: adjustChatRequest,
	}, cfg)
}

var efforts = chattools.Efforts{
	{Model: "gpt-5.4", Levels: []string{"none", "low", "medium", "high", "xhigh"}},
	{Model: "gpt-5.5", Levels: []string{"none", "low", "medium", "high", "xhigh"}},
	{Model: "gpt-6-astra", Levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{Model: "gpt-6.1-sol", Levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{Model: "gpt-6.2-", Levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{Model: "gpt-6.3-", Levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{Levels: []string{"none", "low", "medium", "high", "xhigh", "max"}},
}

func invalidResponse(problem string) error {
	return apierror.InvalidResponse("OpenAI " + problem)
}
