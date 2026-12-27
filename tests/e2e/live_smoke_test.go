package e2e

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/pkg/client"
)

// liveCheck asks models for something. Their names are aliases of the configuration.
type liveCheck struct {
	name   string
	models []string
	run    func(ctx context.Context, g *liveGateway) error
}

func TestLiveSmoke(t *testing.T) {
	if os.Getenv("POLARIS_LIVE_SMOKE") != "1" {
		t.Skip("make live-smoke runs this with real providers")
	}
	smoke := suite{prefix: "POLARIS_LIVE_SMOKE_", strict: os.Getenv("POLARIS_LIVE_SMOKE_STRICT") == "1"}
	g := startGateway(t, nil)
	runSmoke(t, g, smoke, smokeChecks(t, g))
}

func runSmoke(t *testing.T, g *liveGateway, smoke suite, checks []liveCheck) {
	t.Helper()
	asked := false
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			smoke.require(t, g, check.models...)
			asked = true
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			if err := check.run(ctx, g); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("usage", func(t *testing.T) {
		if !asked {
			t.Skip("no model was asked")
		}
		if err := g.recorded(t.Context()); err != nil {
			t.Error(err)
		}
	})
}

// recorded waits for the usage records, which the gateway writes in the background.
func (g *liveGateway) recorded(ctx context.Context) error {
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		report, err := g.GetUsage(ctx, &client.UsageParams{GroupBy: "model"})
		if err != nil {
			return err
		}
		if report.TotalRequests > 0 && len(report.ByModel) > 0 {
			return nil
		}
		if time.Now().After(end) {
			return errors.New("the gateway has no usage records")
		}
	}
}

// smokeChecks asks the model behind each alias for everything that it can do according to the
// catalog.
func smokeChecks(t *testing.T, g *liveGateway) []liveCheck {
	t.Helper()
	var checks []liveCheck
	for _, name := range g.aliases {
		check := func(ability string, run func(ctx context.Context, g *liveGateway) error) {
			checks = append(checks, liveCheck{name + ability, []string{name}, run})
		}
		resolution, err := g.configured.Resolve(name, "", nil)
		if err != nil {
			t.Fatalf("model %s: %v", name, err)
		}
		switch resolution.Model.Modality {
		case modality.ModalityChat:
			for _, of := range chatChecks {
				if of.ability == "" || slices.Contains(resolution.Model.Capabilities, of.ability) {
					check("/"+of.name, func(ctx context.Context, g *liveGateway) error { return of.run(ctx, g, name) })
				}
			}
		case modality.ModalityEmbed:
			check("", func(ctx context.Context, g *liveGateway) error { return g.embed(ctx, name, sentence) })
		case modality.ModalityImage:
			check("", func(ctx context.Context, g *liveGateway) error { return g.draw(ctx, name) })
		case modality.ModalityVideo:
			check("", func(ctx context.Context, g *liveGateway) error {
				_, err := g.film(ctx, name)
				return err
			})
		}
	}
	for _, check := range audioChecks {
		if !slices.ContainsFunc(check.models, func(name string) bool { return !slices.Contains(g.aliases, name) }) {
			checks = append(checks, check)
		}
	}
	return checks
}

// audioChecks let one model make the recording that another one has to understand.
var audioChecks = []liveCheck{
	{"openai-audio", []string{"openai-realtime", "openai-transcription"}, func(ctx context.Context, g *liveGateway) error {
		recording, err := g.say(ctx, "openai-realtime", "marin", "manual")
		if err != nil {
			return err
		}
		return g.transcribe(ctx, "openai-transcription", recording)
	}},
	{"bytedance-realtime", []string{"bytedance-audio"}, func(ctx context.Context, g *liveGateway) error {
		_, err := g.say(ctx, "bytedance-audio", "zh_female_vv_jupiter_bigtts", "manual")
		return err
	}},
	{"bytedance-voice", []string{"bytedance-tts", "bytedance-stt"}, func(ctx context.Context, g *liveGateway) error {
		recording, err := g.speak(ctx, "bytedance-tts", "zh_female_vv_uranus_bigtts", "mp3")
		if err != nil {
			return err
		}
		return g.transcribe(ctx, "bytedance-stt", recording)
	}},
	{"bytedance-live-transcription", []string{"bytedance-tts", "bytedance-streaming-asr"}, func(ctx context.Context, g *liveGateway) error {
		recording, err := g.speak(ctx, "bytedance-tts", "zh_female_vv_uranus_bigtts", "pcm")
		if err != nil {
			return err
		}
		return g.transcribeLive(ctx, "bytedance-streaming-asr", recording)
	}},
}
