// Package bedrock adapts the Amazon Bedrock Runtime API: Converse for chat and
// InvokeModel for Titan embeddings.
package bedrock

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/aws"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const providerName = "Amazon Bedrock"

// Client is the Bedrock Runtime transport.
type Client struct {
	*transport.Client
}

func NewClient(cfg config.ProviderConfig) *Client {
	signer := aws.Signer{
		Service:         "bedrock",
		Region:          strings.TrimSpace(cfg.Location),
		AccessKeyID:     strings.TrimSpace(cfg.AccessKeyID),
		SecretAccessKey: strings.TrimSpace(cfg.AccessKeySecret),
		SessionToken:    strings.TrimSpace(cfg.SessionToken),
	}
	return &Client{transport.New(transport.Options{
		BaseURL:      core.FirstNonEmpty(cfg.BaseURL, "https://bedrock-runtime."+signer.Region+".amazonaws.com"),
		ProviderName: providerName,
		ProviderSlug: "bedrock",
		// Every attempt is signed afresh. Auth runs after Content-Type and Accept
		// are set, so the signature covers them.
		Auth: func(req *http.Request, body []byte) error {
			signer.Sign(req, body, time.Now())
			return nil
		},
		Timeout:         cfg.Timeout,
		Retry:           transport.RetryPolicy{MaxAttempts: cfg.Retry.MaxAttempts, InitialDelay: cfg.Retry.InitialDelay},
		ErrorTranslator: translateError,
	})}
}

func modelPath(requestModel, adapterModel, action string) string {
	return "/model/" + url.PathEscape(core.ProviderModelName(requestModel, adapterModel)) + "/" + action
}

func translateError(name string, status int, header http.Header, body []byte) *apierror.APIError {
	var parsed struct {
		Message string `json:"message"`
		Type    string `json:"__type"`
		Code    string `json:"code"`
	}
	_ = json.Unmarshal(body, &parsed)

	// The header holds "ThrottlingException:http://internal.amazon.com/coral/...".
	kind, _, _ := strings.Cut(header.Get("X-Amzn-Errortype"), ":")
	return apierror.ProviderAPIError(name, status, apierror.ProviderErrorDetails{
		Message: parsed.Message,
		Body:    string(body),
		Code:    core.FirstNonEmpty(parsed.Code, parsed.Type, kind),
	})
}
