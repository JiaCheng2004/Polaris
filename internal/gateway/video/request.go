package video

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

// validate checks what no model accepts.
func validate(req *modality.VideoRequest) error {
	switch {
	case blank(req.Model):
		return apierror.InvalidRequest("missing_model", "model", "Field 'model' is required.")
	case blank(req.Prompt):
		return apierror.InvalidRequest("missing_prompt", "prompt", "Field 'prompt' is required.")
	case req.Duration <= 0:
		return apierror.InvalidRequest("invalid_duration", "duration", "Field 'duration' is required and must be positive.")
	case slices.ContainsFunc(req.ReferenceImages, blank):
		return apierror.InvalidRequest("invalid_reference_images", "reference_images", "Field 'reference_images' must not contain empty entries.")
	case slices.ContainsFunc(req.ReferenceVideos, blank):
		return apierror.InvalidRequest("invalid_reference_videos", "reference_videos", "Field 'reference_videos' must not contain empty entries.")
	case blank(req.FirstFrame) && !blank(req.LastFrame):
		return apierror.InvalidRequest("missing_first_frame", "last_frame", "Field 'last_frame' requires 'first_frame'.")
	}

	// A video either continues given frames or follows references.
	conflict := func(field string) error {
		return apierror.InvalidRequest("conflicting_inputs", field, fmt.Sprintf("Fields 'first_frame' and 'last_frame' cannot be combined with '%s'.", field))
	}
	switch frames, references := !blank(req.FirstFrame), len(req.ReferenceImages)+len(req.ReferenceVideos); {
	case frames && len(req.ReferenceImages) > 0:
		return conflict("reference_images")
	case frames && len(req.ReferenceVideos) > 0:
		return conflict("reference_videos")
	case frames && !blank(req.Audio):
		return conflict("audio")
	case !blank(req.Audio) && references == 0:
		return apierror.InvalidRequest("invalid_audio", "audio", "Field 'audio' requires at least one reference image or reference video.")
	}
	for field, references := range map[string][]string{
		"first_frame": {req.FirstFrame}, "last_frame": {req.LastFrame}, "audio": {req.Audio},
		"reference_images": req.ReferenceImages, "reference_videos": req.ReferenceVideos,
	} {
		for _, reference := range references {
			if err := endpoint.CheckReference(field, reference); err != nil {
				return err
			}
		}
	}
	return nil
}

func blank(text string) bool { return strings.TrimSpace(text) == "" }

// validateFor checks what the operator says about the chosen model.
func validateFor(model provider.Model, req *modality.VideoRequest) error {
	switch {
	case len(model.AllowedDurations) > 0 && !slices.Contains(model.AllowedDurations, req.Duration):
		return apierror.InvalidRequest("invalid_duration", "duration", "Requested duration is not supported by this model. Allowed values: "+list(model.AllowedDurations)+".")
	case model.MaxDuration > 0 && req.Duration > model.MaxDuration:
		return apierror.InvalidRequest("invalid_duration", "duration", "Field 'duration' exceeds the selected model's maximum duration.")
	case !blank(req.AspectRatio) && !endpoint.Offers(model.AspectRatios, req.AspectRatio):
		return apierror.InvalidRequest("unsupported_aspect_ratio", "aspect_ratio", "Requested aspect ratio is not supported by this model.")
	case !blank(req.Resolution) && !endpoint.Offers(model.Resolutions, req.Resolution):
		return apierror.InvalidRequest("unsupported_resolution", "resolution", "Requested resolution is not supported by this model.")
	}
	return nil
}

func list(values []int) string {
	texts := make([]string, len(values))
	for i, value := range values {
		texts[i] = strconv.Itoa(value)
	}
	return strings.Join(texts, ", ")
}

// capabilities returns what a model needs to serve the request.
func capabilities(req *modality.VideoRequest) []modality.Capability {
	needed := []modality.Capability{modality.CapabilityTextToVideo}
	if !blank(req.FirstFrame) {
		needed[0] = modality.CapabilityImageToVideo
	}
	for _, option := range []struct {
		used       bool
		capability modality.Capability
	}{
		{!blank(req.LastFrame), modality.CapabilityLastFrame},
		{len(req.ReferenceImages) > 0, modality.CapabilityReferenceImages},
		{len(req.ReferenceVideos) > 0, modality.CapabilityVideoInput},
		{!blank(req.Audio), modality.CapabilityAudioInput},
		{req.WithAudio, modality.CapabilityNativeAudio},
	} {
		if option.used {
			needed = append(needed, option.capability)
		}
	}
	return needed
}

func estimate(model provider.Model, req *modality.VideoRequest) pricing.EstimateRequest {
	estimate := endpoint.Estimate(model)
	estimate.VideoSeconds = float64(req.Duration)
	estimate.VideoResolution = req.Resolution
	estimate.VideoWithAudio = req.WithAudio
	return estimate
}
