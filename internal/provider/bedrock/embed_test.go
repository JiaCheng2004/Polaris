package bedrock

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const testEmbedModel = "bedrock/amazon.titan-embed-text-v2:0"

func TestEmbed(t *testing.T) {
	var inputs []string
	client := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/model/amazon.titan-embed-text-v2:0/invoke" {
			t.Errorf("path = %s", r.URL.EscapedPath())
		}
		var request embedRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !request.Normalize {
			t.Errorf("request = %+v, %v", request, err)
		}
		inputs = append(inputs, request.InputText)
		_, _ = io.WriteString(w, `{"embedding":[0.25,-0.5],"inputTextTokenCount":7}`)
	})
	adapter := NewEmbedAdapter(client, testEmbedModel)

	response, err := adapter.Embed(context.Background(), &modality.EmbedRequest{Model: testEmbedModel, Input: modality.NewMultiEmbedInput("a", "b")})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(inputs, []string{"a", "b"}) || len(response.Data) != 2 || response.Data[1].Index != 1 || response.Usage.PromptTokens != 14 || response.Usage.TotalTokens != 14 {
		t.Errorf("inputs %q, response %+v", inputs, response)
	}
	if got := response.Data[0].Embedding.Float32; !slices.Equal(got, []float32{0.25, -0.5}) {
		t.Errorf("embedding = %v", got)
	}

	response, err = adapter.Embed(context.Background(), &modality.EmbedRequest{Input: modality.NewSingleEmbedInput("a"), EncodingFormat: "base64"})
	if err != nil {
		t.Fatal(err)
	}
	if got := response.Data[0].Embedding.Base64; got != "AACAPgAAAL8=" || response.Model != testEmbedModel {
		t.Errorf("base64 embedding = %q of %s", got, response.Model)
	}
}

func TestEmbedChecksDimensions(t *testing.T) {
	client := connectTo(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"embedding":[0.25,-0.5],"inputTextTokenCount":7}`)
	})
	for dimensions, want := range map[int]struct {
		status int
		code   string
	}{
		384: {http.StatusBadRequest, "invalid_dimensions"},
		256: {http.StatusBadGateway, "provider_invalid_response"}, // the answer has two
	} {
		_, err := NewEmbedAdapter(client, testEmbedModel).Embed(context.Background(), &modality.EmbedRequest{
			Input: modality.NewSingleEmbedInput("a"), Dimensions: &dimensions,
		})
		wantError(t, err, want.status, want.code)
	}
}
