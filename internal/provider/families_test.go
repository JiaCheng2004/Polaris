package provider

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// Circuits, limits, and the retry budget know a provider by its name in the configuration.
func TestRequestsCountForTheirProvider(t *testing.T) {
	chat := func(ctx context.Context, registry *Registry, id string) error {
		adapter, err := registry.GetChatAdapter(id)
		if err != nil {
			return err
		}
		_, err = adapter.Complete(ctx, &modality.ChatRequest{Model: id, Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewTextContent("Hello")}}})
		return err
	}
	video := func(ctx context.Context, registry *Registry, id string) error {
		adapter, err := registry.GetVideoAdapter(id)
		if err != nil {
			return err
		}
		_, err = adapter.Generate(ctx, &modality.VideoRequest{Model: id, Prompt: "A paper lantern"})
		return err
	}
	for name := range connectors() {
		model, kind, call := "model", modality.ModalityChat, chat
		switch name {
		case "google-vertex": // needs a token first, so its own package has this test
			continue
		case "replicate":
			model, kind, call = "minimax/hailuo-02", modality.ModalityVideo, video
		}
		t.Run(name, func(t *testing.T) {
			registry, _ := newRegistry(t, map[string]config.ProviderConfig{name: {
				ProviderConnection: config.ProviderConnection{APIKey: "key", AccessKeyID: "id", AccessKeySecret: "secret", Location: "us-east-1", BaseURL: "http://127.0.0.1:1"},
				Models:             map[string]config.ModelConfig{model: {Modality: kind}},
			}}, config.RoutingConfig{})
			ctx, gate := executiontest.Record(t.Context())
			gate.Refusal = errors.New("the circuit is open")
			err := call(ctx, registry, name+"/"+model)
			if want := []string{"admit " + name + " "}; err == nil || !slices.Equal(gate.Events(), want) {
				t.Errorf("events = %q, want %q; error = %v", gate.Events(), want, err)
			}
		})
	}
}
