package e2e

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
	"github.com/JiaCheng2004/Polaris/pkg/client"
)

// thinker imitates Google and OpenAI with a model that asks for the weather in two cities, one
// after the other. It can answer only if it gets back what it thought before each call.
func thinker(t *testing.T) http.HandlerFunc {
	cities, thoughts := []string{"Paris", "Oslo"}, []string{"c2VjcmV0", "dHdpY2U="}
	return func(w http.ResponseWriter, r *http.Request) {
		content, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		request, openai := string(content), strings.HasSuffix(r.URL.Path, "/responses")
		result, thought := `"functionResponse"`, `"thoughtSignature":%q`
		if openai {
			result, thought = `"function_call_output"`, `"encrypted_content":%q`
		}
		calls, said := strings.Count(request, result), word
		for i := range calls {
			if !strings.Contains(request, fmt.Sprintf(thought, thoughts[i])) {
				said = "I forgot what I thought."
			}
		}

		var answer string
		switch asks := calls < len(cities); {
		case openai && asks:
			answer = fmt.Sprintf(`{"type":"reasoning","id":"rs_%[1]d","summary":[],"encrypted_content":%[2]q},
				{"type":"function_call","id":"fc_%[1]d","call_id":"call_%[1]d","name":"weather","arguments":"{\"city\":\"%[3]s\"}"}`, calls, thoughts[calls], cities[calls])
		case openai:
			answer = fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}`, said)
		case asks:
			answer = fmt.Sprintf(`{"thoughtSignature":%q,"functionCall":{"name":"weather","args":{"city":%q}}}`, thoughts[calls], cities[calls])
		default:
			answer = fmt.Sprintf(`{"text":%q}`, said)
		}
		if openai {
			answer = `{"status":"completed","output":[` + answer + `],"usage":{"input_tokens":9,"output_tokens":9,"total_tokens":18}}`
		} else {
			answer = `{"candidates":[{"content":{"role":"model","parts":[` + answer + `]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":9,"totalTokenCount":18}}`
		}
		if strings.Contains(r.URL.Path, "stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			answer = "data: " + answer + "\n\n"
		}
		_, _ = io.WriteString(w, answer)
	}
}

func startThinker(t *testing.T) *liveGateway {
	server := httptest.NewServer(thinker(t))
	t.Cleanup(server.Close)
	return startGateway(t, func(cfg *config.Config) {
		for name, settings := range cfg.Providers {
			settings.ProviderConnection = config.ProviderConnection{}
			if name == "openai" || name == "google" {
				settings.APIKey, settings.BaseURL = "key", server.URL
			}
			cfg.Providers[name] = settings
		}
	})
}

// forwarding sends every request with the same X-Request-ID, like a service that passes on the
// one that it was called with.
type forwarding struct{}

func (forwarding) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("X-Request-ID", "forwarded")
	return http.DefaultTransport.RoundTrip(request)
}

// A client that knows nothing about the provider sends the items of its answers back as they
// are.
func TestReasoningSurvivesFunctionCalls(t *testing.T) {
	caller, err := client.New(startThinker(t).url, client.WithHTTPClient(&http.Client{Transport: forwarding{}}))
	if err != nil {
		t.Fatal(err)
	}
	whole := func(request *client.InteractionRequest) (*client.InteractionResponse, error) {
		return caller.CreateInteraction(t.Context(), request)
	}
	streamed := func(request *client.InteractionRequest) (*client.InteractionResponse, error) {
		stream, err := caller.StreamInteraction(t.Context(), request)
		if err != nil {
			return nil, err
		}
		defer func() { _ = stream.Close() }()
		for stream.Next() {
		}
		answer, _ := stream.Result()
		return answer, stream.Err()
	}
	for _, conversation := range []struct {
		name, model string
		ask         func(*client.InteractionRequest) (*client.InteractionResponse, error)
	}{
		{"Google", "google/gemini-4-neon", whole},
		{"Google, streamed", "google/gemini-4-neon", streamed},
		{"OpenAI", "openai/gpt-6-luna", whole},
	} {
		t.Run(conversation.name, func(t *testing.T) {
			request := &client.InteractionRequest{
				ProtocolVersion: protocolv1.Version, Model: conversation.model,
				Input: []client.InteractionItem{{ID: "question", Type: protocolv1.ItemTypeMessage, Message: &client.InteractionMessage{
					Role: protocolv1.RoleUser, Content: []client.InteractionContentPart{{Type: protocolv1.ContentTypeInputText, Text: new("How is the weather?")}},
				}}},
				Tools: []client.InteractionTool{{Type: protocolv1.ToolTypeFunction, Function: &client.FunctionTool{
					Name: "weather", InputSchema: []byte(`{"type":"object"}`),
				}}},
				Output: client.OutputSpec{Modalities: []client.OutputModality{protocolv1.OutputModalityText}},
			}
			for range 2 {
				answer, err := conversation.ask(request)
				if err != nil {
					t.Fatal(err)
				}
				if answer.Status != protocolv1.InteractionStatusRequiresAction {
					t.Fatalf("answer = %+v", answer)
				}
				call := answer.Output[len(answer.Output)-1].FunctionCall
				request.Input = append(append(request.Input, answer.Output...), client.InteractionItem{
					ID: "result_of_" + call.CallID, Type: protocolv1.ItemTypeFunctionResult, FunctionResult: &client.FunctionResult{
						CallID: call.CallID, Content: []client.InteractionContentPart{{Type: protocolv1.ContentTypeInputText, Text: new("Sunny.")}},
					},
				})
			}
			answer, err := conversation.ask(request)
			if err != nil {
				t.Fatal(err)
			}
			if got := *answer.Output[0].Message.Content[0].Text; got != word {
				t.Errorf("the model says %q", got)
			}
		})
	}
}

func TestFunctionsExample(t *testing.T) {
	example := exec.CommandContext(t.Context(), "go", "run", "./examples/go/functions")
	example.Env = append(os.Environ(), "POLARIS_BASE_URL="+startThinker(t).url, "POLARIS_MODEL=google/gemini-4-neon", "POLARIS_API_KEY=")
	var output, calls bytes.Buffer
	example.Stdout, example.Stderr = &output, &calls
	if err := example.Run(); err != nil {
		t.Fatalf("%v: %s", err, &calls)
	}
	if got := output.String(); got != word+"\n" {
		t.Errorf("the example prints %q", got)
	}
	if got := calls.String(); !strings.Contains(got, `weather({"city":"Paris"}) = 18`) || !strings.Contains(got, `weather({"city":"Oslo"}) = 4`) {
		t.Errorf("the example calls %s", got)
	}
}
