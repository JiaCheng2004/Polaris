package catalog

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestDefaultCatalogLoadsAndValidates(t *testing.T) {
	t.Parallel()

	cat, err := Default()
	if err != nil {
		t.Fatalf("Default() error = %v", err)
	}
	for _, id := range []string{"openai/gpt-6.2-sol", "openai/gpt-image-2.6-flare", "anthropic/claude-opus-5-6"} {
		if _, ok := cat.Lookup(id); !ok {
			t.Errorf("%s is not in the embedded catalog", id)
		}
	}
	for _, id := range []string{"deepseek/deepseek-v4-flash", "deepseek/deepseek-v4-pro"} {
		entry, ok := cat.Lookup(id)
		if !ok {
			t.Fatalf("expected %s in embedded catalog", id)
		}
		if entry.ContextWindow != 1000000 {
			t.Fatalf("%s context_window = %d, want 1000000", id, entry.ContextWindow)
		}
		if entry.MaxOutputTokens != 384000 {
			t.Fatalf("%s max_output_tokens = %d, want 384000", id, entry.MaxOutputTokens)
		}
		if !slices.Contains(entry.Capabilities, modality.CapabilityReasoning) {
			t.Fatalf("%s missing reasoning capability: %#v", id, entry.Capabilities)
		}
	}
	if family, ok := cat.Family("claude-opus-5-6"); !ok || family.DisplayName != "Claude Opus 5.6" {
		t.Fatalf("family = %#v, %v", family, ok)
	}
}

// A model of the catalog needs no settings in a configuration, and production
// refuses models without limits. The entries of three providers do not reach that
// yet.
func TestEntriesAreComplete(t *testing.T) {
	t.Parallel()

	incomplete := []string{"bytedance", "deepseek", "qwen"}
	cat, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range cat.Entries() {
		if slices.Contains(incomplete, entry.Provider) {
			continue
		}
		has := func(capability modality.Capability) bool { return slices.Contains(entry.Capabilities, capability) }
		var complete bool
		switch entry.Modality {
		case modality.ModalityChat:
			complete = has(modality.CapabilityStreaming) && entry.MaxOutputTokens > 0 && entry.MaxOutputTokens <= entry.ContextWindow
		case modality.ModalityEmbed:
			complete = entry.ContextWindow > 0 && entry.Dimensions > 0
		case modality.ModalityImage:
			complete = has(modality.CapabilityGeneration) && len(entry.OutputFormats) > 0
		case modality.ModalityVideo:
			complete = has(modality.CapabilityTextToVideo) && len(entry.AllowedDurations) > 0 && len(entry.Resolutions) > 0 && len(entry.OutputFormats) > 0
		case modality.ModalityVoice:
			complete = has(modality.CapabilitySTT) != has(modality.CapabilityTTS) && len(entry.Formats) > 0 && has(modality.CapabilityTTS) == (len(entry.Voices) > 0)
		case modality.ModalityAudio:
			complete = has(modality.CapabilityAudioInput) && has(modality.CapabilityAudioOutput) && entry.MaxOutputTokens > 0 && len(entry.Voices) > 0
		}
		if !complete {
			t.Errorf("%s is incomplete: %+v", entry.ID(), entry)
		}
	}
}

// The gateway asks a model only for these capabilities, so any other in the catalog
// would promise something that no request can use.
func TestCapabilitiesBelongToTheModality(t *testing.T) {
	t.Parallel()

	meaningful := map[modality.Modality]string{
		modality.ModalityChat: "streaming function_calling vision json_mode reasoning audio_input pdf_input document_input file_reference " +
			"hosted_tool_web_search hosted_tool_code_interpreter hosted_tool_computer_use hosted_tool_url_context",
		modality.ModalityImage: "generation editing multi_reference",
		modality.ModalityVideo: "text_to_video image_to_video last_frame reference_images video_input audio_input native_audio",
		modality.ModalityVoice: "stt tts streaming",
		modality.ModalityAudio: "audio_input audio_output",
	}
	cat, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range cat.Entries() {
		for _, capability := range entry.Capabilities {
			if !slices.Contains(strings.Fields(meaningful[entry.Modality]), string(capability)) {
				t.Errorf("%s: %s means nothing for modality %s", entry.ID(), capability, entry.Modality)
			}
		}
	}
}

func TestParseCatalogRefusesMistakes(t *testing.T) {
	t.Parallel()

	entry := func(name string, settings ...string) string {
		text := fmt.Sprintf(`
  - provider: maker
    model_id: %[1]s
    display_name: %[1]s
    family_id: %[1]s
    family_display_name: %[1]s
    modality: chat
    capabilities: [streaming]
    status: ga
    verification_class: strict
    doc_url: https://example.com/%[1]s
    last_verified: "2026-04-22"
`, name)
		for _, setting := range settings {
			key, _, _ := strings.Cut(setting, ":")
			var kept []string
			for line := range strings.Lines(text) {
				if !strings.HasPrefix(line, "    "+key+":") {
					kept = append(kept, line)
				}
			}
			text = strings.Join(kept, "") + "    " + setting + "\n"
		}
		return text
	}
	if _, err := parseCatalog([]byte("models:" + entry("alpha", `aliases: ["Alpha"]`) + entry("beta", `family_aliases: ["Beta"]`))); err != nil {
		t.Fatalf("valid catalog: %v", err)
	}
	for name, test := range map[string]struct{ models, want string }{
		"nothing":              {" []", "empty"},
		"unknown key":          {entry("alpha", "context_windov: 5"), "context_windov"},
		"same model twice":     {entry("alpha") + entry("alpha"), "duplicate model entry"},
		"same alias twice":     {entry("alpha", `aliases: ["A"]`) + entry("beta", `aliases: ["A"]`), "collides"},
		"same family alias":    {entry("alpha", `family_aliases: ["A"]`) + entry("beta", `family_aliases: ["A"]`), "collides"},
		"family of two kinds":  {entry("alpha", "family_id: f", "family_display_name: F") + entry("beta", "family_id: f", "family_display_name: F", "modality: embed"), "inconsistent modality"},
		"unknown capability":   {entry("alpha", "capabilities: [flying]"), "invalid capability"},
		"no documentation":     {entry("alpha", `doc_url: ""`), "doc_url is required"},
		"no verification date": {entry("alpha", "last_verified: today"), "invalid last_verified"},
		"no status":            {entry("alpha", `status: ""`), "invalid status"},
	} {
		if _, err := parseCatalog([]byte("models:" + test.models)); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error = %v, want one with %q", name, err, test.want)
		}
	}
}
