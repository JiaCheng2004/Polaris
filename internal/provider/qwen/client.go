// Package qwen is the adapter for Alibaba's Qwen Model Studio.
package qwen

import (
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
)

type Client = openaicompat.Client

func NewClient(cfg config.ProviderConfig) *Client {
	return openaicompat.NewClient(openaicompat.Profile{
		Slug:          "qwen",
		Name:          "Qwen",
		BaseURL:       "https://dashscope.aliyuncs.com/compatible-mode/v1",
		AdjustRequest: adjustChatRequest,
	}, cfg)
}
