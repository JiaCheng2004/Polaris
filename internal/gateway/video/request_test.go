package video

import (
	"net/http"
	"slices"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestRefusedRequests(t *testing.T) {
	g := newGateway(t, nil)
	const image, clip = `"https://example.com/image.png"`, `"https://example.com/clip.mp4"`
	for name, test := range map[string]struct{ fields, code, param string }{
		"no JSON":                       {`"model":`, "invalid_json", ""},
		"unknown field":                 {`"model":"` + film + `","prompt":"x","duration":8,"seed":1`, "invalid_json", "seed"},
		"no model":                      {`"prompt":"x","duration":8`, "missing_model", "model"},
		"unknown model":                 {`"model":"replicate/acme/nothing","prompt":"x","duration":8`, "unknown_model", "model"},
		"no prompt":                     {`"model":"` + film + `","prompt":" ","duration":8`, "missing_prompt", "prompt"},
		"no duration":                   {`"model":"` + film + `","prompt":"x"`, "invalid_duration", "duration"},
		"negative duration":             {`"model":"` + film + `","prompt":"x","duration":-8`, "invalid_duration", "duration"},
		"duration not offered":          {`"model":"` + film + `","prompt":"x","duration":9`, "invalid_duration", "duration"},
		"duration too long":             {`"model":"` + fixed + `","prompt":"x","duration":11`, "invalid_duration", "duration"},
		"aspect ratio":                  {`"model":"` + film + `","prompt":"x","duration":8,"aspect_ratio":"1:1"`, "unsupported_aspect_ratio", "aspect_ratio"},
		"resolution":                    {`"model":"` + film + `","prompt":"x","duration":8,"resolution":"4k"`, "unsupported_resolution", "resolution"},
		"last frame alone":              {`"model":"` + film + `","prompt":"x","duration":8,"last_frame":` + image, "missing_first_frame", "last_frame"},
		"frame and images":              {`"model":"` + film + `","prompt":"x","duration":8,"first_frame":` + image + `,"reference_images":[` + image + `]`, "conflicting_inputs", "reference_images"},
		"frame and videos":              {`"model":"` + film + `","prompt":"x","duration":8,"first_frame":` + image + `,"reference_videos":[` + clip + `]`, "conflicting_inputs", "reference_videos"},
		"frame and audio":               {`"model":"` + film + `","prompt":"x","duration":8,"first_frame":` + image + `,"audio":` + clip, "conflicting_inputs", "audio"},
		"audio alone":                   {`"model":"` + film + `","prompt":"x","duration":8,"audio":` + clip, "invalid_audio", "audio"},
		"empty reference image":         {`"model":"` + film + `","prompt":"x","duration":8,"reference_images":[""]`, "invalid_reference_images", "reference_images"},
		"empty reference video":         {`"model":"` + film + `","prompt":"x","duration":8,"reference_videos":["  "]`, "invalid_reference_videos", "reference_videos"},
		"frame in private storage":      {`"model":"` + film + `","prompt":"x","duration":8,"first_frame":"gs://a/b.png"`, "media_url_not_allowed", "first_frame"},
		"last frame there":              {`"model":"` + film + `","prompt":"x","duration":8,"first_frame":` + image + `,"last_frame":"gs://a/b.png"`, "media_url_not_allowed", "last_frame"},
		"reference image there":         {`"model":"` + film + `","prompt":"x","duration":8,"reference_images":[` + image + `,"gs://a/b.png"]`, "media_url_not_allowed", "reference_images"},
		"reference video there":         {`"model":"` + film + `","prompt":"x","duration":8,"reference_videos":["gs://a/b.mp4"]`, "media_url_not_allowed", "reference_videos"},
		"sound there":                   {`"model":"` + film + `","prompt":"x","duration":8,"reference_images":[` + image + `],"audio":"gs://a/b.wav"`, "media_url_not_allowed", "audio"},
		"image for a model of text":     {`"model":"` + fixed + `","prompt":"x","duration":8,"first_frame":` + image, "capability_missing", "model"},
		"sound from a model of silence": {`"model":"` + fixed + `","prompt":"x","duration":8,"with_audio":true`, "capability_missing", "model"},
	} {
		t.Run(name, func(t *testing.T) {
			response := g.create("{"+test.fields+"}", "a")
			status := http.StatusBadRequest
			if test.code == "unknown_model" {
				status = http.StatusNotFound
			}
			wantError(t, response, status, test.code)
			if param := decode[apierror.ErrorEnvelope](t, response, status).Error.Param; param != test.param {
				t.Errorf("param = %q, want %q", param, test.param)
			}
			if len(g.provider.calls) != 0 || len(g.jobs.jobs) != 0 || g.keys.state("a") != "" {
				t.Error("a refused request had consequences")
			}
		})
	}
}

func TestCapabilities(t *testing.T) {
	for name, test := range map[string]struct {
		request modality.VideoRequest
		needed  []modality.Capability
	}{
		"text":   {modality.VideoRequest{AspectRatio: "16:9"}, []modality.Capability{modality.CapabilityTextToVideo}},
		"image":  {modality.VideoRequest{FirstFrame: "a"}, []modality.Capability{modality.CapabilityImageToVideo}},
		"frames": {modality.VideoRequest{FirstFrame: "a", LastFrame: "b"}, []modality.Capability{modality.CapabilityImageToVideo, modality.CapabilityLastFrame}},
		"references": {modality.VideoRequest{ReferenceImages: []string{"a"}, ReferenceVideos: []string{"b"}, Audio: "c"},
			[]modality.Capability{modality.CapabilityTextToVideo, modality.CapabilityReferenceImages, modality.CapabilityVideoInput, modality.CapabilityAudioInput}},
		"sound": {modality.VideoRequest{WithAudio: true}, []modality.Capability{modality.CapabilityTextToVideo, modality.CapabilityNativeAudio}},
	} {
		if needed := capabilities(&test.request); !slices.Equal(needed, test.needed) {
			t.Errorf("%s: capabilities = %q, want %q", name, needed, test.needed)
		}
	}
}
