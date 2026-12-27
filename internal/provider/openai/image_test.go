package openai

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"reflect"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

type formFile struct{ name, contentType, content string }

func readForm(t *testing.T, request *recorded) (map[string]string, map[string]formFile) {
	t.Helper()
	mediaType, params, err := mime.ParseMediaType(request.contentType)
	if err != nil || mediaType != "multipart/form-data" {
		t.Fatalf("content type = %q, %v", request.contentType, err)
	}
	fields, files := map[string]string{}, map[string]formFile{}
	reader := multipart.NewReader(bytes.NewReader(request.body), params["boundary"])
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			return fields, files
		}
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(part)
		if err != nil {
			t.Fatal(err)
		}
		if part.FileName() != "" {
			files[part.FormName()] = formFile{part.FileName(), part.Header.Get("Content-Type"), string(content)}
		} else {
			fields[part.FormName()] = string(content)
		}
	}
}

func TestImageGenerate(t *testing.T) {
	t.Parallel()

	const inline = `{"created":7,"data":[{"b64_json":"AQID","revised_prompt":"dusk"}]}`
	for name, tc := range map[string]struct {
		model, format, response string
		wantBody                string
		want                    modality.ImageResultData
	}{
		"GPT Image, inline": {
			"gpt-image-2.6-sunburst", "b64_json", inline,
			`{"model":"gpt-image-2.6-sunburst","prompt":"p","n":1,"size":"1024x1024"}`,
			modality.ImageResultData{B64JSON: "AQID", RevisedPrompt: "dusk"},
		},
		"GPT Image has no hosted URLs": {
			"gpt-image-2.6-sunburst", "url", inline,
			`{"model":"gpt-image-2.6-sunburst","prompt":"p","n":1,"size":"1024x1024"}`,
			modality.ImageResultData{URL: "data:image/png;base64,AQID", RevisedPrompt: "dusk"},
		},
		"another model": {
			"other-image-model", "url", `{"created":7,"data":[{"url":"https://x/y.png"}]}`,
			`{"model":"other-image-model","prompt":"p","n":1,"size":"1024x1024","response_format":"url"}`,
			modality.ImageResultData{URL: "https://x/y.png"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, request := newRecordingClient(t, reply(http.StatusOK, "application/json", tc.response))
			response, err := NewImageAdapter(client, "openai/"+tc.model).Generate(t.Context(), &modality.ImageRequest{
				Prompt: "p", N: 1, Size: "1024x1024", ResponseFormat: tc.format,
			})
			if err != nil {
				t.Fatal(err)
			}
			if request.path != "/v1/images/generations" || string(request.body) != tc.wantBody {
				t.Errorf("request = %s %s, want %s", request.path, request.body, tc.wantBody)
			}
			if response.Created != 7 || len(response.Data) != 1 || response.Data[0] != tc.want {
				t.Errorf("response = %#v", response)
			}
		})
	}
}

func TestImageUsage(t *testing.T) {
	t.Parallel()

	split := func(text, images int) modality.ImageTokenCounts {
		return modality.ImageTokenCounts{TextTokens: text, ImageTokens: images}
	}
	for usage, want := range map[string]*modality.ImageUsage{
		`null`: nil,
		`{"input_tokens":50,"input_tokens_details":{"text_tokens":10,"image_tokens":40},"output_tokens":60,"output_tokens_details":{"image_tokens":55,"text_tokens":5},"total_tokens":110}`: {
			InputTokens: 50, InputTokensDetails: split(10, 40), OutputTokens: 60, OutputTokensDetails: split(5, 55), TotalTokens: 110,
		},
		// The answer is an image unless OpenAI says something else.
		`{"input_tokens":50,"output_tokens":60}`: {
			InputTokens: 50, InputTokensDetails: split(50, 0), OutputTokens: 60, OutputTokensDetails: split(0, 60), TotalTokens: 110,
		},
		`{"input_tokens":5,"input_tokens_details":{"image_tokens":9},"output_tokens":1,"output_tokens_details":{"text_tokens":9}}`: {
			InputTokens: 5, InputTokensDetails: split(0, 5), OutputTokens: 1, OutputTokensDetails: split(1, 0), TotalTokens: 6,
		},
	} {
		client, _ := newRecordingClient(t, reply(http.StatusOK, "application/json", `{"data":[{"b64_json":"AQID"}],"usage":`+usage+`}`))
		response, err := NewImageAdapter(client, "openai/gpt-image-2.6-sunburst").Generate(t.Context(), &modality.ImageRequest{})
		if err != nil || !reflect.DeepEqual(response.Usage, want) {
			t.Errorf("%s: usage = %+v, %v; want %+v", usage, response, err, want)
		}
	}
}

func TestImageRefusesInvalidResponses(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ format, response string }{
		"no images":            {"url", `{"data":[]}`},
		"empty image":          {"url", `{"data":[{}]}`},
		"URL instead of bytes": {"b64_json", `{"data":[{"url":"https://x/y.png"}]}`},
		"malformed bytes":      {"b64_json", `{"data":[{"b64_json":"?"}]}`},
		"negative usage":       {"b64_json", `{"data":[{"b64_json":"AQID"}],"usage":{"output_tokens":-1}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, _ := newRecordingClient(t, reply(http.StatusOK, "application/json", tc.response))
			_, err := NewImageAdapter(client, "openai/gpt-image-2.6-sunburst").Generate(t.Context(), &modality.ImageRequest{ResponseFormat: tc.format})
			wantCode(t, err, http.StatusBadGateway, "provider_invalid_response")
		})
	}
}

func TestImageEdit(t *testing.T) {
	t.Parallel()

	client, request := newRecordingClient(t, reply(http.StatusOK, "application/json", `{"data":[{"b64_json":"AQID"}]}`))
	response, err := NewImageAdapter(client, "openai/gpt-image-2.6-flare").Edit(t.Context(), &modality.ImageEditRequest{
		Prompt: "edit this", N: 2, ResponseFormat: "b64_json",
		Image: []byte("image"), ImageType: "image/webp", Mask: []byte("mask"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Data) != 1 || response.Data[0].B64JSON != "AQID" {
		t.Errorf("response = %#v", response)
	}
	fields, files := readForm(t, request)
	if request.path != "/v1/images/edits" || len(fields) != 3 || fields["model"] != "gpt-image-2.6-flare" || fields["prompt"] != "edit this" || fields["n"] != "2" {
		t.Errorf("request = %s %v", request.path, fields)
	}
	if want := (formFile{"image.webp", "image/webp", "image"}); files["image"] != want {
		t.Errorf("image = %#v, want %#v", files["image"], want)
	}
	if want := (formFile{"mask.png", "image/png", "mask"}); files["mask"] != want {
		t.Errorf("mask = %#v, want %#v", files["mask"], want)
	}
}
