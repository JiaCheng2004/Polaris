package conversation

import (
	"context"
	"errors"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/execution"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

// ownCalls makes the model calls that the gateway needs for itself: the judge of the
// guardrails and the embeddings of the semantic cache. They go straight to the
// adapter, so they are never judged or cached in turn.
type ownCalls struct{ runtime *gwruntime.Holder }

func (o ownCalls) resolve(name string, kind modality.Modality) (*provider.Registry, string, error) {
	snapshot := o.runtime.Current()
	if snapshot == nil || snapshot.Registry == nil {
		return nil, "", errors.New("the model registry is unavailable")
	}
	resolution, err := snapshot.Registry.Resolve(name, kind, nil)
	if err != nil {
		return nil, "", err
	}
	return snapshot.Registry, resolution.Model.ID, nil
}

// Complete implements guardrails.Judge.
func (o ownCalls) Complete(ctx context.Context, name, prompt string) (string, error) {
	registry, model, err := o.resolve(name, modality.ModalityChat)
	if err != nil {
		return "", err
	}
	adapter, err := registry.GetChatAdapter(model)
	if err != nil {
		return "", err
	}
	response, err := adapter.Complete(execution.WithModel(ctx, model), &modality.ChatRequest{
		Model:    model,
		Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewTextContent(prompt)}},
	})
	if err != nil {
		return "", err
	}
	if response == nil || len(response.Choices) == 0 {
		return "", errors.New("the model returned no answer")
	}
	return plainText(response.Choices[0].Message.Content), nil
}

// Embed implements semcache.Embedder.
func (o ownCalls) Embed(ctx context.Context, name, text string) ([]float32, error) {
	registry, model, err := o.resolve(name, modality.ModalityEmbed)
	if err != nil {
		return nil, err
	}
	adapter, err := registry.GetEmbedAdapter(model)
	if err != nil {
		return nil, err
	}
	response, err := adapter.Embed(execution.WithModel(ctx, model), &modality.EmbedRequest{Model: model, Input: modality.EmbedInput{Single: &text}})
	if err != nil {
		return nil, err
	}
	if response == nil || len(response.Data) == 0 || len(response.Data[0].Embedding.Float32) == 0 {
		return nil, errors.New("the model returned no embedding")
	}
	return response.Data[0].Embedding.Float32, nil
}

// plainText returns the text of a message without its other parts.
func plainText(content modality.MessageContent) string {
	if content.Text != nil {
		return *content.Text
	}
	var text strings.Builder
	for _, part := range content.Parts {
		if part.Type == "text" {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}
