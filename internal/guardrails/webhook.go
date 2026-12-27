package guardrails

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	maxWebhookResponseBytes = 1 << 20
	maxWebhookFindings      = 1000
)

// HTTPClient sends the request of a webhook detector.
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// webhookClients keeps one client per URL, so that calls reuse connections.
type webhookClients struct {
	create      func(url string) (HTTPClient, error)
	classifiers map[string]*webhookClassifier
}

func (c *webhookClients) classifier(address string) classifier {
	if known := c.classifiers[address]; known != nil {
		return known
	}
	create := c.create
	if create == nil {
		create = newWebhookClient
	}
	created := &webhookClassifier{url: address}
	if address == "" {
		created.err = errors.New("no url is configured")
	} else {
		created.client, created.err = create(address)
	}
	if c.classifiers == nil {
		c.classifiers = map[string]*webhookClassifier{}
	}
	c.classifiers[address] = created
	return created
}

// newWebhookClient returns a client that connects only to public addresses. It
// follows redirects within the scheme of address, so that content sent over
// HTTPS never continues over plain HTTP.
func newWebhookClient(address string) (HTTPClient, error) {
	parsed, err := url.Parse(address)
	if err != nil {
		return nil, errors.New("the url is invalid")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && scheme != "http" {
		return nil, errors.New("the url must use https or http")
	}
	return transport.NewSSRFClient(config.FileSSRFConfig{AllowedSchemes: []string{scheme}}, maxRemoteTimeout, nil), nil
}

// webhookClassifier sends texts to an HTTP endpoint of the operator.
type webhookClassifier struct {
	url    string
	client HTTPClient
	err    error // why there is no client
}

type webhookRequest struct {
	Texts []string `json:"texts"`
}

type webhookResponse struct {
	// Findings must be present, though it can be null, as which some encoders write
	// an empty list: an answer of another kind must not pass as "nothing found".
	Findings json.RawMessage `json:"findings"`
}

type webhookFinding struct {
	TextIndex *int   `json:"text_index"`
	Type      string `json:"type"`
	Start     int    `json:"start"`
	End       int    `json:"end"`
}

func (w *webhookClassifier) classify(ctx context.Context, texts []string) ([]remoteFinding, error) {
	if w.err != nil {
		return nil, w.err
	}
	payload, err := json.Marshal(webhookRequest{Texts: texts})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("the url is invalid")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxWebhookResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("the webhook answered with status %d", resp.StatusCode)
	}
	if len(body) > maxWebhookResponseBytes {
		return nil, fmt.Errorf("the answer is larger than %d bytes", maxWebhookResponseBytes)
	}
	return parseWebhookAnswer(body, len(texts))
}

func parseWebhookAnswer(body []byte, texts int) ([]remoteFinding, error) {
	var answer webhookResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, errors.New("the answer is not valid JSON")
	}
	if answer.Findings == nil {
		return nil, errors.New(`the answer has no "findings"`)
	}
	var reported []webhookFinding
	if err := json.Unmarshal(answer.Findings, &reported); err != nil {
		return nil, errors.New(`the "findings" of the answer are not valid`)
	}
	if len(reported) > maxWebhookFindings {
		return nil, fmt.Errorf("the answer has more than %d findings", maxWebhookFindings)
	}
	findings := make([]remoteFinding, len(reported))
	for i, f := range reported {
		findings[i] = remoteFinding{typ: f.Type, start: f.Start, end: f.End}
		if f.TextIndex != nil {
			findings[i].text = *f.TextIndex
		} else if texts > 1 {
			return nil, errors.New(`a finding has no "text_index"`)
		}
	}
	return findings, nil
}
