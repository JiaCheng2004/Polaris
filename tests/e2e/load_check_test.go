package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
)

// loadScenario sends requests and returns how long each of them has taken.
type loadScenario struct {
	name     string
	requests int
	models   []string
	run      func(ctx context.Context, g *liveGateway) ([]time.Duration, error)
}

func TestLoadCheck(t *testing.T) {
	if os.Getenv("POLARIS_LOAD_CHECK") != "1" {
		t.Skip("make load-check runs this with real providers")
	}
	report := runLoad(t, startGateway(t, forLoad), suite{prefix: "POLARIS_LOAD_"})
	t.Log("\n" + report)
	if path := os.Getenv("POLARIS_LOAD_REPORT"); path != "" {
		if err := os.WriteFile(path, []byte(report), 0o600); err != nil {
			t.Error(err)
		}
	}
}

// forLoad lets the gateway answer as fast as it can.
func forLoad(cfg *config.Config) {
	cfg.Cache.ResponseCache.Enabled = true
	cfg.Cache.RateLimit.Enabled = false
}

// runLoad returns a report in Markdown.
func runLoad(t *testing.T, g *liveGateway, load suite) string {
	t.Helper()
	var report strings.Builder
	_, _ = fmt.Fprintf(&report, "# Load check of %s\n\n| Scenario | Result | Requests | Median | Slowest |\n| --- | --- | ---: | ---: | ---: |\n", time.Now().UTC().Format(time.RFC3339))
	for _, scenario := range loadScenarios(t, g, load) {
		result, times := "skipped", []time.Duration(nil)
		t.Run(scenario.name, func(t *testing.T) {
			if scenario.requests == 0 {
				t.Skip("no requests are wanted")
			}
			load.require(t, g, scenario.models...)
			result = "failed"
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Minute)
			defer cancel()
			var err error
			if times, err = scenario.run(ctx, g); err == nil {
				err = g.healthy(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			result = "passed"
		})
		median, slowest := "", ""
		if len(times) > 0 {
			slices.Sort(times)
			median, slowest = times[len(times)/2].Round(time.Millisecond).String(), times[len(times)-1].Round(time.Millisecond).String()
		}
		_, _ = fmt.Fprintf(&report, "| %s | %s | %d | %s | %s |\n", scenario.name, result, len(times), median, slowest)
	}
	return report.String()
}

func loadScenarios(t *testing.T, g *liveGateway, load suite) []loadScenario {
	t.Helper()
	chats, others := count(t, "POLARIS_LOAD_CHAT_REPEATS", 20), count(t, "POLARIS_LOAD_SYNC_REPEATS", 3)
	burst, videos, sessions := count(t, "POLARIS_LOAD_BURST_PARALLEL", 5), count(t, "POLARIS_LOAD_VIDEO_JOBS", 5), count(t, "POLARIS_LOAD_AUDIO_SESSIONS", 5)
	const chat, vectors, pictures, speaker, writer = "openai-chat", "openai-embed", "openai-image", "openai-realtime", "openai-transcription"
	films := []string{"google-video", "replicate-video", "bytedance-video", "bytedance-video-fast"}
	available := slices.DeleteFunc(slices.Clone(films), func(name string) bool {
		reason, _ := load.obstacle(g, name)
		return reason != ""
	})
	if len(available) > 0 {
		films = available
	}
	return []loadScenario{
		{"one after the other", chats + others, []string{chat, pictures}, func(ctx context.Context, g *liveGateway) ([]time.Duration, error) {
			times, err := repeat(chats, func(int) error { return answers(ctx, g, chat) })
			if err != nil {
				return times, err
			}
			drawing, err := repeat(others, func(int) error { return g.draw(ctx, pictures) })
			return append(times, drawing...), err
		}},
		{"from the cache", others, []string{vectors}, func(ctx context.Context, g *liveGateway) ([]time.Duration, error) {
			return repeat(others+1, func(i int) error { return g.embedCached(ctx, vectors, i > 0) })
		}},
		{"at the same time", burst, []string{chat, vectors, pictures, speaker, writer}, func(ctx context.Context, g *liveGateway) ([]time.Duration, error) {
			recording, err := g.say(ctx, speaker, "marin", "manual")
			if err != nil {
				return nil, err
			}
			return atOnce(burst, func(i int) error {
				switch i % 5 {
				case 0:
					return answers(ctx, g, chat)
				case 1:
					return g.embed(ctx, vectors, fmt.Sprintf("%s This is text %d.", sentence, i))
				case 2:
					return streams(ctx, g, chat)
				case 3:
					return g.draw(ctx, pictures)
				default:
					return g.transcribe(ctx, writer, recording)
				}
			})
		}},
		{"realtime sessions", sessions, []string{speaker}, func(ctx context.Context, g *liveGateway) ([]time.Duration, error) {
			return atOnce(sessions, func(i int) error {
				turns := "manual"
				if i == 0 {
					turns = "server_vad"
				}
				_, err := g.say(ctx, speaker, "marin", turns)
				return err
			})
		}},
		{"videos", videos, films, func(ctx context.Context, g *liveGateway) ([]time.Duration, error) {
			return atOnce(videos, func(i int) error {
				job, err := g.film(ctx, films[i%len(films)])
				if err != nil {
					return err
				}
				return g.watch(ctx, job)
			})
		}},
	}
}

// count reads how often something should happen. With 0, a scenario is left out.
func count(t *testing.T, variable string, usual int) int {
	t.Helper()
	text := os.Getenv(variable)
	if text == "" {
		return usual
	}
	number, err := strconv.Atoi(text)
	if err != nil || number < 0 {
		t.Fatalf("%s=%s is not a number of requests", variable, text)
	}
	return number
}

func timed(work func() error) (time.Duration, error) {
	start := time.Now()
	err := work()
	return time.Since(start), err
}

// repeat stops at the first error.
func repeat(times int, work func(i int) error) ([]time.Duration, error) {
	var taken []time.Duration
	for i := range times {
		duration, err := timed(func() error { return work(i) })
		if err != nil {
			return taken, fmt.Errorf("request %d: %w", i+1, err)
		}
		taken = append(taken, duration)
	}
	return taken, nil
}

func atOnce(times int, work func(i int) error) ([]time.Duration, error) {
	taken, failures := make([]time.Duration, times), make([]error, times)
	var group sync.WaitGroup
	for i := range times {
		group.Go(func() {
			var err error
			if taken[i], err = timed(func() error { return work(i) }); err != nil {
				failures[i] = fmt.Errorf("request %d: %w", i+1, err)
			}
		})
	}
	group.Wait()
	return taken, errors.Join(failures...)
}

// embedCached asks for the same vector and checks where it comes from, which only the header tells.
func (g *liveGateway) embedCached(ctx context.Context, model string, known bool) error {
	body, err := json.Marshal(map[string]string{"model": model, "input": sentence})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, g.url+"/v1/embeddings", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	want := "miss"
	if known {
		want = "hit"
	}
	if from := response.Header.Get("X-Polaris-Cache"); response.StatusCode != http.StatusOK || from != want {
		return fmt.Errorf("status %d, X-Polaris-Cache %q instead of %q", response.StatusCode, from, want)
	}
	return nil
}

// healthy checks what an operator would look at after the load.
func (g *liveGateway) healthy(ctx context.Context) error {
	for _, path := range []string{"/ready", "/metrics"} {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, g.url+path, http.NoBody)
		if err != nil {
			return err
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return err
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return fmt.Errorf("%s answers %s", path, response.Status)
		}
	}
	return g.recorded(ctx)
}
