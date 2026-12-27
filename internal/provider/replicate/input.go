package replicate

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// The models on Replicate do not agree on the names of their inputs. An official
// model always runs its latest version, whose schema the API provides. Schemas
// change rarely, and a request for one is saved until this time has passed.
const schemaLifetime = time.Hour

// inputSchema caches which inputs one model has.
type inputSchema struct {
	mu      sync.Mutex
	inputs  map[string]json.RawMessage
	expires time.Time
}

func (s *inputSchema) load(ctx context.Context, client *Client, modelPath string) (map[string]json.RawMessage, error) {
	s.mu.Lock()
	inputs, valid := s.inputs, time.Now().Before(s.expires)
	s.mu.Unlock()
	if valid {
		return inputs, nil
	}
	var model struct {
		LatestVersion struct {
			Schema struct {
				Components struct {
					Schemas struct {
						Input struct {
							Properties map[string]json.RawMessage `json:"properties"`
						} `json:"Input"`
					} `json:"schemas"`
				} `json:"components"`
			} `json:"openapi_schema"`
		} `json:"latest_version"`
	}
	// This request starts nothing, so it does not count as a call of the model.
	err := client.JSONValidate(execution.WithModel(ctx, ""), http.MethodGet, modelPath, nil, &model, func() error {
		inputs = model.LatestVersion.Schema.Components.Schemas.Input.Properties
		if len(inputs) == 0 {
			return apierror.InvalidResponse("Replicate did not describe the inputs of the model.")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.inputs, s.expires = inputs, time.Now().Add(schemaLifetime)
	s.mu.Unlock()
	return inputs, nil
}

// buildInput gives the parameters of a request the names that the model uses. If
// the model has no input for a parameter, the request is refused. The exception is
// the length: every request has to state it, but some models only produce one.
func buildInput(req *modality.VideoRequest, declared map[string]json.RawMessage) (map[string]any, error) {
	input := map[string]any{}
	for _, parameter := range []struct {
		field    string
		value    any
		given    bool
		optional bool
		names    []string
	}{
		{field: "prompt", value: req.Prompt, given: true, names: []string{"prompt"}},
		{field: "first_frame", value: req.FirstFrame, given: req.FirstFrame != "", names: []string{"image", "first_frame_image", "start_image", "first_frame"}},
		{field: "last_frame", value: req.LastFrame, given: req.LastFrame != "", names: []string{"last_frame", "last_frame_image", "end_image"}},
		{field: "reference_images", value: req.ReferenceImages, given: len(req.ReferenceImages) > 0, names: []string{"reference_images"}},
		{field: "reference_videos", given: len(req.ReferenceVideos) > 0},
		{field: "audio", given: req.Audio != ""},
		{field: "duration", value: req.Duration, given: req.Duration > 0, optional: true, names: []string{"duration", "seconds"}},
		{field: "aspect_ratio", value: req.AspectRatio, given: req.AspectRatio != "", names: []string{"aspect_ratio"}},
		{field: "resolution", value: req.Resolution, given: req.Resolution != "", names: []string{"resolution"}},
		// Some models add sound, which costs more, unless told otherwise.
		{field: "with_audio", value: req.WithAudio, given: true, optional: !req.WithAudio, names: []string{"generate_audio"}},
	} {
		if !parameter.given {
			continue
		}
		supported := parameter.optional
		for _, name := range parameter.names {
			if _, exists := declared[name]; exists {
				input[name], supported = parameter.value, true
				break
			}
		}
		if !supported {
			return nil, apierror.InvalidRequest(parameter.field+"_not_supported", parameter.field, "The model on Replicate has no input for this field.")
		}
	}
	return input, nil
}
