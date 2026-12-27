package media

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

const (
	pngFile  = "\x89PNG\r\n\x1a\nimage"
	jpegFile = "\xff\xd8\xffimage"
	webpFile = "RIFF\x00\x00\x00\x00WEBPVP8 image"

	twoImages = `{"created":7,"data":[{"b64_json":"AQID"},{"b64_json":"AAAA"}]`
	usage     = `"usage":{"input_tokens":50,"input_tokens_details":{"text_tokens":10,"image_tokens":40},"output_tokens":100,"total_tokens":150}`
)

func TestGenerateImages(t *testing.T) {
	const answer = `{"created":7,"data":[{"b64_json":"AQID"},{"b64_json":"AAAA"}]`
	for name, test := range map[string]struct {
		body, reply, answer string
		reserved, paid      int64
	}{
		"by the image": {
			`{"model":"openai/painter","prompt":"sea","n":3,"response_format":"b64_json"}`, twoImages + `}`, answer + `}`,
			120_000_000, 80_000_000, // it made two of the three
		},
		"with references, which cost nothing": {
			`{"model":"openai/painter","prompt":"sea","n":2,"response_format":"b64_json","reference_images":["https://example.com/a.png"]}`, twoImages + `}`, answer + `}`,
			80_000_000, 80_000_000,
		},
		"by the token": {
			`{"model":"openai/gpt-image-test","prompt":"sea","n":2,"response_format":"b64_json"}`, twoImages + `,` + usage + `}`,
			answer + `,"usage":{"input_tokens":50,"input_tokens_details":{"text_tokens":10,"image_tokens":40},"output_tokens":100,"output_tokens_details":{"text_tokens":0,"image_tokens":100},"total_tokens":150}}`,
			unknownCost, 10*5_000 + 40*8_000 + 100*30_000,
		},
		"by the token, but not reported": {
			`{"model":"openai/gpt-image-test","prompt":"sea","n":2,"response_format":"b64_json"}`, twoImages + `}`, answer + `}`,
			unknownCost, unknownCost,
		},
		"only by the token, but not reported": {
			`{"model":"openai/token-painter","prompt":"sea","n":2,"response_format":"b64_json"}`, twoImages + `}`, answer + `}`,
			unknownCost, unknownCost,
		},
		"by the image and the prompt": {
			`{"model":"openai/captioned-image","prompt":"sea","n":2,"response_format":"b64_json"}`, twoImages + `}`, answer + `}`,
			80_000_000 + (3+256)*1000, 80_000_000 + (3+256)*1000,
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, replies("application/json", test.reply))
			wantBody(t, g.post("/v1/images/generations", test.body), "application/json; charset=utf-8", test.answer)
			g.wantCost(name, test.reserved, test.paid)
			o, reported := g.outcome, strings.Contains(test.reply, "usage")
			if o.Images != 2 || o.Modality != modality.ModalityImage || reported != (o.TokenSource == modality.TokenCountSourceProviderReported) {
				t.Errorf("outcome = %+v", o)
			}
			if again := g.post("/v1/images/generations", test.body); len(g.sent) != 2 || again.Header().Get("X-Polaris-Cache") != "bypass" {
				t.Errorf("the images came from the cache: %v", again.Header())
			}
		})
	}
}

// Without all prices nobody knows before an image is made what it costs at most.
func TestImageEstimate(t *testing.T) {
	for rates, want := range map[string]struct {
		generated, edited bool // whether tokens that nobody knows yet cost something
		input             int
	}{
		"output_per_image: 1":                                {},
		"output_per_image: 1, input_per_mtok: 1":             {edited: true, input: 3 + 256},
		"output_per_image: 1, input_image_token_per_mtok: 1": {edited: true},
		"output_per_mtok: 1":                                 {generated: true, edited: true},
		"output_image_token_per_mtok: 1":                     {generated: true, edited: true},
		"input_per_mtok: 0, output_image_token_per_mtok: 0":  {},
	} {
		file := filepath.Join(t.TempDir(), "prices.yaml")
		if err := os.WriteFile(file, []byte("version: 1\nmodels:\n  openai/m: {pricing: {"+rates+"}}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		prices, err := pricing.Load(file)
		if err != nil {
			t.Fatalf("%s: %v", rates, err)
		}
		generated, tokens := imageEstimate(prices, provider.Model{ID: "openai/m"}, "sea", 2, false)
		_, sent := imageEstimate(prices, provider.Model{ID: "openai/m"}, "sea", 2, true)
		if tokens != want.generated || sent != want.edited || generated.InputTokens != want.input || generated.Images != 2 {
			t.Errorf("%s: %t for a new image, %t for a changed one, estimate %+v, want %+v", rates, tokens, sent, generated, want)
		}
	}
}

func TestEditImage(t *testing.T) {
	form := func(more map[string]string) map[string]string {
		fields := map[string]string{"model": "openai/gpt-image-test", "prompt": "brighter", "n": " 2 ", "size": "1024x1024", "response_format": "b64_json", "routing": `{"providers":["openai"]}`}
		maps.Copy(fields, more)
		return fields
	}
	for name, test := range map[string]struct {
		sent upload // by the caller
		got  upload // by OpenAI
	}{
		"PNG":                {upload{"image", "sea.png", "image/png", pngFile}, upload{"image", "image.png", "image/png", pngFile}},
		"JPEG":               {upload{"image", "sea.jpg", "", jpegFile}, upload{"image", "image.jpeg", "image/jpeg", jpegFile}},
		"canvas of a page":   {upload{"image", "blob", "application/octet-stream", webpFile}, upload{"image", "image.webp", "image/webp", webpFile}},
		"with a wrong label": {upload{"image", "sea.gif", "image/gif", pngFile}, upload{"image", "image.png", "image/png", pngFile}},
	} {
		g := newGateway(t, replies("application/json", twoImages+`,`+usage+`}`))
		response := g.form("/v1/images/edits", form(nil), test.sent, upload{"mask", "blob", "", pngFile})
		if response.Code != http.StatusOK {
			t.Errorf("%s: %d: %s", name, response.Code, response.Body)
			continue
		}
		fields, files := g.lastForm()
		if !maps.Equal(fields, map[string]string{"model": "gpt-image-test", "prompt": "brighter", "n": "2", "size": "1024x1024"}) {
			t.Errorf("%s: OpenAI got the fields %v", name, fields)
		}
		if files["image"] != test.got || files["mask"] != (upload{"mask", "mask.png", "image/png", pngFile}) {
			t.Errorf("%s: OpenAI got the files %+v", name, files)
		}
		g.wantCost(name, unknownCost, 10*5_000+40*8_000+100*30_000)
	}

	g := newGateway(t, replies("application/json", twoImages+`}`))
	image := upload{"image", "a.png", "", pngFile}
	for name, test := range map[string]struct {
		fields      map[string]string
		files       []upload
		code, param string
	}{
		"no image":         {form(nil), nil, "missing_image", "image"},
		"empty image":      {form(nil), []upload{{"image", "a.png", "", ""}}, "missing_image", "image"},
		"another file":     {form(nil), []upload{{"image", "a.png", "image/png", "GIF89a"}}, "invalid_image_format", "image"},
		"JPEG as mask":     {form(nil), []upload{image, {"mask", "a.png", "", jpegFile}}, "invalid_mask_format", "mask"},
		"no number":        {form(map[string]string{"n": "two"}), []upload{image}, "invalid_n", "n"},
		"too many":         {form(map[string]string{"n": "11"}), []upload{image}, "invalid_n", "n"},
		"no prompt":        {form(map[string]string{"prompt": " "}), []upload{image}, "missing_prompt", "prompt"},
		"malformed option": {form(map[string]string{"routing": "openai"}), []upload{image}, "invalid_routing", "routing"},
		"unknown field":    {form(map[string]string{"quality": "high"}), []upload{image}, "unknown_multipart_field", "quality"},
		"two images":       {form(nil), []upload{image, image}, "duplicate_multipart_field", "image"},
	} {
		wantRefusal(t, name, g.form("/v1/images/edits", test.fields, test.files...), http.StatusBadRequest, test.code, test.param)
	}
	wantRefusal(t, "JSON", g.post("/v1/images/edits", `{}`), http.StatusBadRequest, "invalid_multipart", "")
	if len(g.sent) != 0 {
		t.Error("a refused edit was sent to OpenAI")
	}
}

func TestImageRefusals(t *testing.T) {
	g := newGateway(t, replies("application/json", twoImages+`}`))
	for body, want := range map[string][2]string{
		`{"prompt":"x"}`:                                                              {"missing_model", "model"},
		`{"model":"openai/painter"}`:                                                  {"missing_prompt", "prompt"},
		`{"model":"openai/painter","prompt":"x","n":-1}`:                              {"invalid_n", "n"},
		`{"model":"openai/painter","prompt":"x","n":11}`:                              {"invalid_n", "n"},
		`{"model":"openai/painter","prompt":"x","response_format":"png"}`:             {"invalid_response_format", "response_format"},
		`{"model":"openai/painter","prompt":"x","reference_images":["https://a",""]}`: {"invalid_reference_images", "reference_images"},
		`{"model":"openai/painter","prompt":"x","reference_images":["s3://a/b"]}`:     {"media_url_not_allowed", "reference_images"},
	} {
		wantRefusal(t, body, g.post("/v1/images/generations", body), http.StatusBadRequest, want[0], want[1])
	}
	if len(g.sent) != 0 {
		t.Error("a refused request was sent to OpenAI")
	}

	response := g.post("/v1/images/generations", `{"model":"openai/painter","prompt":"x","n":10}`)
	var answer modality.ImageResponse
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || len(answer.Data) != 2 || answer.Data[0].URL != "data:image/png;base64,AQID" {
		t.Errorf("images are not returned as URLs by default: %s", response.Body)
	}
}
