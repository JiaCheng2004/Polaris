package google

import (
	"math"
	"net/http"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestEmbed(t *testing.T) {
	server := newAPI(t, http.StatusOK, `{"embeddings":[{"values":[3,4]},{"values":[0,0]}],"usageMetadata":{"promptTokenCount":5}}`)
	dimensions := 2
	response, err := NewEmbedAdapter(server.Client, "google/gemini-embedding-001").Embed(t.Context(), &modality.EmbedRequest{
		Model: "google/gemini-embedding-001", Input: modality.NewMultiEmbedInput("hello", "world"), Dimensions: &dimensions,
	})
	if err != nil {
		t.Fatal(err)
	}
	if server.path != "/v1beta/models/gemini-embedding-001:batchEmbedContents" {
		t.Errorf("path = %q", server.path)
	}
	assertJSON(t, server.body, `{"requests":[
		{"model":"models/gemini-embedding-001","content":{"parts":[{"text":"hello"}]},"outputDimensionality":2},
		{"model":"models/gemini-embedding-001","content":{"parts":[{"text":"world"}]},"outputDimensionality":2}
	]}`)
	first := response.Data[0].Embedding.Float32
	if len(response.Data) != 2 || math.Abs(float64(first[0])-0.6) > 1e-6 || math.Abs(float64(first[1])-0.8) > 1e-6 {
		t.Errorf("a shortened vector must have unit length: %v", first)
	}
	if second := response.Data[1]; second.Index != 1 || second.Embedding.Float32[0] != 0 {
		t.Errorf("second embedding = %+v", second)
	}
	if want := (modality.EmbedUsage{PromptTokens: 5, TotalTokens: 5, Source: modality.TokenCountSourceProviderReported}); response.Usage != want {
		t.Errorf("usage = %+v", response.Usage)
	}
}

func TestEmbedKeepsFullVectors(t *testing.T) {
	server := newAPI(t, http.StatusOK, `{"embeddings":[{"values":[3,4]}]}`)
	response, err := NewEmbedAdapter(server.Client, "google/gemini-embedding-2").Embed(t.Context(), &modality.EmbedRequest{
		Input: modality.NewSingleEmbedInput("hello"), EncodingFormat: "base64",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := response.Data[0].Embedding.Base64; got != "AABAQAAAgEA=" {
		t.Errorf("embedding = %q", got)
	}
	if response.Usage != (modality.EmbedUsage{}) || response.Model != "google/gemini-embedding-2" {
		t.Errorf("response = %+v", response)
	}
}

func TestEmbedRefusesInconsistentAnswers(t *testing.T) {
	dimensions := 2
	for name, reply := range map[string]string{
		"missing vector":   `{"embeddings":[{"values":[1,2]}]}`,
		"empty vector":     `{"embeddings":[{"values":[1,2]},{}]}`,
		"other size":       `{"embeddings":[{"values":[1,2]},{"values":[1,2,3]}]}`,
		"all another size": `{"embeddings":[{"values":[1,2,3]},{"values":[1,2,3]}]}`,
		"negative tokens":  `{"embeddings":[{"values":[1,2]},{"values":[1,2]}],"usageMetadata":{"promptTokenCount":-1}}`,
	} {
		_, err := NewEmbedAdapter(newAPI(t, http.StatusOK, reply).Client, "google/x").Embed(t.Context(), &modality.EmbedRequest{
			Input: modality.NewMultiEmbedInput("a", "b"), Dimensions: &dimensions,
		})
		if codeOf(err) != "provider_invalid_response" {
			t.Errorf("%s: %v", name, err)
		}
	}
}
