package provider

import (
	"cmp"
	"encoding/json"
	"slices"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestListModels(t *testing.T) {
	registry, _ := newRegistry(t, map[string]config.ProviderConfig{
		"qwen": {APIKey: "key", Models: map[string]config.ModelConfig{"qwen3.5-plus": {
			Modality: modality.ModalityChat, MaxOutputTokens: 16384,
			Capabilities: []modality.Capability{modality.CapabilityStreaming, modality.CapabilityFunctionCalling, modality.CapabilityHostedToolWebSearch},
		}}},
		"replicate": {APIKey: "key", Models: map[string]config.ModelConfig{"minimax/hailuo-02": {
			Modality: modality.ModalityVideo, Capabilities: []modality.Capability{modality.CapabilityTextToVideo},
		}}},
	}, config.RoutingConfig{
		Aliases:   map[string]string{"default-chat": "qwen/qwen3.5-plus"},
		Selectors: map[string]config.RoutingSelector{"any-chat": {Modality: modality.ModalityChat}},
	})

	models := registry.ListModels(false)
	if len(models) != 2 || models[0].ID != "qwen/qwen3.5-plus" || models[1].ID != "replicate/minimax/hailuo-02" {
		t.Fatalf("ListModels(false) = %+v", models)
	}
	chat := models[0]
	if chat.Object != "model" || chat.Kind != "provider_variant" || chat.ProviderVariant != chat.ID || chat.MaxOutputTokens != 16384 || chat.ResolvesTo != "" {
		t.Errorf("chat model = %+v", chat)
	}
	if want := (ModelCapabilityFlags{Chat: true, Streaming: true, ToolCalling: true}); chat.CapabilityFlags != want {
		t.Errorf("capability flags = %+v, want %+v", chat.CapabilityFlags, want)
	}
	if want := (ModelLifecycle{Enabled: true, Status: "ga", Stability: "stable", VerificationClass: chat.VerificationClass}); chat.Lifecycle != want {
		t.Errorf("lifecycle = %+v, want %+v", chat.Lifecycle, want)
	}
	if want := []ModelHostedTool{{Name: "web_search", Capability: string(modality.CapabilityHostedToolWebSearch), ResolvedServerSide: true}}; !slices.Equal(chat.HostedTools, want) {
		t.Errorf("hosted tools = %+v, want %+v", chat.HostedTools, want)
	}
	if !slices.Contains(chat.Aliases, "default-chat") || !slices.Contains(chat.Aliases, "Qwen3.5 Plus") || !slices.IsSorted(chat.Aliases) {
		t.Errorf("aliases = %q, want the configured and the catalog aliases in order", chat.Aliases)
	}

	names := registry.ListModels(true)
	if !slices.IsSortedFunc(names, func(a, b Model) int { return cmp.Compare(a.ID, b.ID) }) {
		t.Error("ListModels(true) is not sorted")
	}
	listed := map[string]Model{}
	for _, entry := range names {
		if _, twice := listed[entry.ID]; twice {
			t.Errorf("%s is listed twice", entry.ID)
		}
		listed[entry.ID] = entry
		if resolution, err := registry.Resolve(entry.ID, "", nil); err != nil {
			t.Errorf("%s is listed but does not resolve: %v", entry.ID, err)
		} else if entry.ResolvesTo != "" && (resolution.Model.ID != entry.ResolvesTo || resolution.Mode != entry.Kind) {
			t.Errorf("%s is listed as %s for %s, but resolves by %s to %s", entry.ID, entry.Kind, entry.ResolvesTo, resolution.Mode, resolution.Model.ID)
		}
	}
	for name, kind := range map[string]string{
		"default-chat": "alias", "Qwen3.5 Plus": "alias", "qwen3.5-plus": "family", "any-chat": "selector", "qwen/qwen3.5-plus": "provider_variant",
	} {
		entry := listed[name]
		if entry.Kind != kind || entry.ProviderVariant != "qwen/qwen3.5-plus" || entry.Provider != "qwen" || !entry.CapabilityFlags.Chat {
			t.Errorf("%s is listed as %+v, want kind %s", name, entry, kind)
		}
	}
	if entry := listed["default-chat"]; entry.ResolvesTo != "qwen/qwen3.5-plus" || entry.Aliases != nil {
		t.Errorf("alias entry = %+v", entry)
	}

	names[0].ID, models[0].ID = "changed", "changed"
	if registry.ListModels(true)[0].ID == "changed" || registry.ListModels(false)[0].ID == "changed" {
		t.Error("a caller changed the registry")
	}
}

func TestListModelsIsNeverNull(t *testing.T) {
	registry, _ := newRegistry(t, nil, config.RoutingConfig{})
	for _, includeAliases := range []bool{false, true} {
		encoded, err := json.Marshal(registry.ListModels(includeAliases))
		if err != nil || string(encoded) != "[]" {
			t.Errorf("ListModels(%v) encodes as %s, %v", includeAliases, encoded, err)
		}
	}
}

func TestCapabilityFlags(t *testing.T) {
	for name, test := range map[string]struct {
		kind       modality.Modality
		capability modality.Capability
		want       ModelCapabilityFlags
	}{
		"vision":           {modality.ModalityChat, modality.CapabilityVision, ModelCapabilityFlags{Chat: true, Vision: true}},
		"PDF input":        {modality.ModalityChat, modality.CapabilityPDFInput, ModelCapabilityFlags{Chat: true, FileInput: true}},
		"documents":        {modality.ModalityChat, modality.CapabilityDocumentInput, ModelCapabilityFlags{Chat: true, FileInput: true}},
		"provider files":   {modality.ModalityChat, modality.CapabilityFileReference, ModelCapabilityFlags{Chat: true, FileInput: true}},
		"image generation": {modality.ModalityImage, modality.CapabilityGeneration, ModelCapabilityFlags{ImageGeneration: true}},
		"image editing":    {modality.ModalityImage, modality.CapabilityEditing, ModelCapabilityFlags{ImageEdit: true}},
		"text to video":    {modality.ModalityVideo, modality.CapabilityTextToVideo, ModelCapabilityFlags{VideoGeneration: true}},
		"image to video":   {modality.ModalityVideo, modality.CapabilityImageToVideo, ModelCapabilityFlags{VideoGeneration: true}},
		"video generation": {modality.ModalityVideo, modality.CapabilityGeneration, ModelCapabilityFlags{VideoGeneration: true}},
		"unrelated":        {modality.ModalityEmbed, modality.CapabilityGeneration, ModelCapabilityFlags{}},
	} {
		if got := capabilityFlags(test.kind, []modality.Capability{test.capability}); got != test.want {
			t.Errorf("%s: %+v, want %+v", name, got, test.want)
		}
	}
}

func TestRoutingMetadata(t *testing.T) {
	registry, _ := newRegistry(t, map[string]config.ProviderConfig{"openai": {APIKey: "key", Models: map[string]config.ModelConfig{
		"gpt-6.2-sol":            {Modality: modality.ModalityChat, Capabilities: []modality.Capability{modality.CapabilityStreaming}},
		"gpt-image-2.6-sunburst": {Modality: modality.ModalityImage, Capabilities: []modality.Capability{modality.CapabilityGeneration, modality.CapabilityEditing}},
	}}}, config.RoutingConfig{
		Aliases:   map[string]string{"default-image": "openai/gpt-image-2.6-sunburst", "broken": "openai/none"},
		Selectors: map[string]config.RoutingSelector{"default-chat": {Modality: modality.ModalityChat, CostTier: "low"}, "unmatched": {Modality: modality.ModalityVideo}},
	})
	got, err := json.Marshal(registry.RoutingMetadata())
	if err != nil {
		t.Fatal(err)
	}
	const image = `{"alias":"default-image","model":"openai/gpt-image-2.6-sunburst","provider":"openai","modality":"image","capabilities":["generation","editing"]}`
	want := `{"aliases":[{"alias":"default-image","target":"openai/gpt-image-2.6-sunburst","resolves_to":"openai/gpt-image-2.6-sunburst","kind":"alias"}],` +
		`"selectors":[{"alias":"default-chat","resolves_to":"openai/gpt-6.2-sol","modality":"chat","cost_tier":"low"}],` +
		`"defaults":{"chat":{"alias":"default-chat","model":"openai/gpt-6.2-sol","provider":"openai","modality":"chat","capabilities":["streaming"]},` +
		`"image_edit":` + image + `,"image_generation":` + image + `}}`
	if string(got) != want {
		t.Errorf("RoutingMetadata() =\n%s\nwant\n%s", got, want)
	}

	empty, _ := newRegistry(t, nil, config.RoutingConfig{})
	if got, err := json.Marshal(empty.RoutingMetadata()); err != nil || string(got) != "{}" {
		t.Errorf("RoutingMetadata() without routes = %s, %v", got, err)
	}
}
