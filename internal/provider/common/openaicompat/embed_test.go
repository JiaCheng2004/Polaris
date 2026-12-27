package openaicompat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func embed(t *testing.T, body string, dimensions *int) (*modality.EmbedResponse, error) {
	t.Helper()
	adapter := NewEmbedAdapter(newTestClient(t, reply("application/json", body)), "test/embedder")
	return adapter.Embed(context.Background(), &modality.EmbedRequest{
		Model:      "test/embedder",
		Input:      modality.NewMultiEmbedInput("a", "b"),
		Dimensions: dimensions,
	})
}

func TestEmbedRequest(t *testing.T) {
	t.Parallel()

	var body string
	adapter := NewEmbedAdapter(newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/embeddings" {
			t.Errorf("path = %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":"AACAPw=="}],"model":"embedder","usage":{"prompt_tokens":4}}`))
	}), "test/embedder")
	response, err := adapter.Embed(context.Background(), &modality.EmbedRequest{
		Model:          "test/embedder",
		Routing:        &modality.RoutingOptions{},
		Input:          modality.NewSingleEmbedInput("a"),
		EncodingFormat: "base64",
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"model":"embedder","input":"a","encoding_format":"base64"}`; body != want {
		t.Errorf("request = %s, want %s", body, want)
	}
	if response.Model != "test/embedder" || response.Data[0].Embedding.Base64 != "AACAPw==" || response.Usage.TotalTokens != 4 {
		t.Errorf("response = %#v", response)
	}
}

func TestEmbedReturnsVectorsInInputOrder(t *testing.T) {
	t.Parallel()

	one := 1
	for name, body := range map[string]string{
		"in order":      `{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[2]}]}`,
		"out of order":  `{"data":[{"index":1,"embedding":[2]},{"index":0,"embedding":[1]}]}`,
		"without index": `{"data":[{"embedding":[1]},{"embedding":[2]}]}`,
		"always zero":   `{"data":[{"index":0,"embedding":[1]},{"index":0,"embedding":[2]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response, err := embed(t, body, &one)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := json.Marshal(response.Data)
			if want := `[{"object":"embedding","index":0,"embedding":[1]},{"object":"embedding","index":1,"embedding":[2]}]`; string(got) != want {
				t.Errorf("data = %s, want %s", got, want)
			}
		})
	}
}

func TestEmbedRefusesInvalidResponses(t *testing.T) {
	t.Parallel()

	one := 1
	for name, tc := range map[string]struct {
		body       string
		dimensions *int
	}{
		"too few vectors":     {`{"data":[{"index":0,"embedding":[1]}]}`, nil},
		"duplicate index":     {`{"data":[{"index":1,"embedding":[1]},{"index":1,"embedding":[2]}]}`, nil},
		"index out of range":  {`{"data":[{"index":0,"embedding":[1]},{"index":2,"embedding":[2]}]}`, nil},
		"empty vector":        {`{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[]}]}`, nil},
		"empty vectors":       {`{"data":[{"index":0,"embedding":[]},{"index":1,"embedding":[]}]}`, nil},
		"unequal vectors":     {`{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[2,3]}]}`, nil},
		"other dimensions":    {`{"data":[{"index":0,"embedding":[1,1]},{"index":1,"embedding":[2,2]}]}`, &one},
		"malformed base64":    {`{"data":[{"index":0,"embedding":"AACAPw=="},{"index":1,"embedding":"?"}]}`, nil},
		"rubbish after it":    {`{"data":[{"index":0,"embedding":"AACAPw=="},{"index":1,"embedding":"AACAPw==?"}]}`, nil},
		"partial base64 item": {`{"data":[{"index":0,"embedding":"AACAPw=="},{"index":1,"embedding":"AAA="}]}`, nil},
		"negative usage":      {`{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[2]}],"usage":{"prompt_tokens":-1}}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := embed(t, tc.body, tc.dimensions)
			wantError(t, err, http.StatusBadGateway, "provider_invalid_response", apierror.ClassTransient)
		})
	}

	_, err := (&embedResponse{}).vectors("Test", 0, nil)
	wantError(t, err, http.StatusBadGateway, "provider_invalid_response", apierror.ClassTransient)
	_, err = embed(t, `{"error":{"message":"slow down","code":429}}`, nil)
	wantError(t, err, http.StatusTooManyRequests, "provider_rate_limit", apierror.ClassTransient)
}
