package media

import (
	"net/http"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestEmbed(t *testing.T) {
	g := newGateway(t, replies("application/json", `{"object":"list","model":"embedder-v2","data":[{"object":"embedding","index":0,"embedding":[1,0.5]}],"usage":{"prompt_tokens":3,"total_tokens":3}}`))
	const answer = `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[1,0.5]}],"model":"openai/embedder","usage":{"prompt_tokens":3,"total_tokens":3,"source":"provider_reported"}}`

	response := g.post("/v1/embeddings", `{"model":"embeddings","input":"four","dimensions":2,"routing":{"providers":["openai"]}}`)
	wantBody(t, response, "application/json; charset=utf-8", answer)
	if sent := string(g.sent[0].body); sent != `{"model":"embedder","input":"four","dimensions":2,"encoding_format":"float"}` {
		t.Errorf("OpenAI got %s", sent)
	}
	g.wantCost("a new request", (64+4+16)*1000, 3000)
	if o := g.outcome; o.Model != "openai/embedder" || o.PromptTokens != 3 || o.Modality != modality.ModalityEmbed || !o.UsageComplete || o.StatusCode != http.StatusOK {
		t.Errorf("outcome = %+v", o)
	}

	response = g.post("/v1/embeddings", `{"model":"openai/embedder","input":"four","dimensions":2,"encoding_format":"float"}`)
	wantBody(t, response, "application/json; charset=utf-8", answer)
	if len(g.sent) != 1 || response.Header().Get("X-Polaris-Cache") != "hit" || len(g.budget.reserved) != 1 {
		t.Errorf("the same request was sent again: %d, %v", len(g.sent), response.Header())
	}

	g.answer = replies("application/json", `{"data":[{"index":0,"embedding":"AACAPw=="},{"index":1,"embedding":"AAAAAA=="}]}`)
	response = g.post("/v1/embeddings", `{"model":"embeddings","input":["one","two"],"encoding_format":"base64"}`)
	wantBody(t, response, "application/json; charset=utf-8",
		`{"object":"list","data":[{"object":"embedding","index":0,"embedding":"AACAPw=="},{"object":"embedding","index":1,"embedding":"AAAAAA=="}],"model":"openai/embedder","usage":{"prompt_tokens":0,"total_tokens":0,"source":"unavailable"}}`)
	reserved := int64(64+3+16+3+16) * 1000
	g.wantCost("no usage reported", reserved, reserved)
}

// The size of a vector is limited only if it is known for the model.
func TestEmbeddingDimensions(t *testing.T) {
	for body, vector := range map[string]string{
		`{"model":"openai/embedder","input":"x","dimensions":4}`:     "[1,0,0,0]",
		`{"model":"openai/new-embedder","input":"x","dimensions":5}`: "[1,0,0,0,0]",
	} {
		g := newGateway(t, replies("application/json", `{"data":[{"index":0,"embedding":`+vector+`}]}`))
		if response := g.post("/v1/embeddings", body); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), vector) {
			t.Errorf("%s: %d: %s", body, response.Code, response.Body)
		}
	}
}

func TestEmbedRefusals(t *testing.T) {
	g := newGateway(t, fails(http.StatusBadRequest, "too long"))
	for body, want := range map[string][2]string{
		`{"input":"x"}`:                                            {"missing_model", "model"},
		`{"model":"embeddings"}`:                                   {"missing_input", "input"},
		`{"model":"embeddings","input":[]}`:                        {"missing_input", "input"},
		`{"model":"embeddings","input":["x"," "]}`:                 {"invalid_input", "input"},
		`{"model":"embeddings","input":[1,2]}`:                     {"invalid_json", "input[0]"},
		`{"model":"embeddings","input":"x","dimensions":0}`:        {"invalid_dimensions", "dimensions"},
		`{"model":"embeddings","input":"x","dimensions":5}`:        {"invalid_dimensions", "dimensions"},
		`{"model":"embeddings","input":"x","encoding_format":"x"}`: {"invalid_encoding_format", "encoding_format"},
		`{"model":"embeddings","input":"x","typo":1}`:              {"invalid_json", "typo"},
	} {
		wantRefusal(t, body, g.post("/v1/embeddings", body), http.StatusBadRequest, want[0], want[1])
	}
	if len(g.sent) != 0 || len(g.budget.reserved) != 0 {
		t.Errorf("a refused request was sent to OpenAI: %v", g.sent)
	}
	wantRefusal(t, "another kind of model", g.post("/v1/embeddings", `{"model":"openai/painter","input":"x"}`), http.StatusBadRequest, "modality_mismatch", "model")

	response := g.post("/v1/embeddings", `{"model":"embeddings","input":"x"}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "too long") {
		t.Errorf("%d: %s", response.Code, response.Body)
	}
	g.wantCost("a request that OpenAI refuses", (64+1+16)*1000, 0)
	if o := g.outcome; o.StatusCode != http.StatusBadRequest || o.Model != "openai/embedder" {
		t.Errorf("outcome = %+v", o)
	}
}
