package google

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const oneImage = `{"candidates":[{"content":{"parts":[
	{"text":"Planning the picture.","thought":true},
	{"inlineData":{"mimeType":"image/png","data":"AAAA"},"thought":true},
	{"text":"A lighthouse"},
	{"inlineData":{"mimeType":"image/jpeg","data":"AQID"}}
]},"finishReason":"STOP"}]}`

func pngImage(t *testing.T, width, height int, transparent ...image.Point) []byte {
	t.Helper()
	picture := image.NewNRGBA(image.Rect(0, 0, width, height))
	for index := range picture.Pix {
		picture.Pix[index] = 0xff
	}
	for _, point := range transparent {
		picture.SetNRGBA(point.X, point.Y, color.NRGBA{R: 0xff})
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, picture); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

func TestGenerateImage(t *testing.T) {
	server := newAPI(t, http.StatusOK, oneImage)
	adapter := NewImageAdapter(server.Client, "google/gemini-nano-banana-3")
	response, err := adapter.Generate(t.Context(), &modality.ImageRequest{
		Prompt: "A lighthouse", N: 1, Size: "2048x2048", Quality: "auto",
		ReferenceImages: []string{"https://example.com/a.png", "https://example.com/b.jpeg?c=d", "iVBORw0KGgo="},
	})
	if err != nil {
		t.Fatal(err)
	}
	if server.path != "/v1beta/models/gemini-nano-banana-3:generateContent" {
		t.Errorf("path = %q", server.path)
	}
	assertJSON(t, server.body, `{
		"contents":[{"role":"user","parts":[
			{"text":"A lighthouse"},
			{"fileData":{"mimeType":"image/png","fileUri":"https://example.com/a.png"}},
			{"fileData":{"mimeType":"image/jpeg","fileUri":"https://example.com/b.jpeg?c=d"}},
			{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgo="}}
		]}],
		"generationConfig":{"responseModalities":["TEXT","IMAGE"],"imageConfig":{"aspectRatio":"1:1","imageSize":"2K"}}
	}`)
	if len(response.Data) != 1 || response.Data[0] != (modality.ImageResultData{URL: "data:image/jpeg;base64,AQID", RevisedPrompt: "A lighthouse"}) {
		t.Errorf("images = %+v", response.Data)
	}
}

func TestEditImage(t *testing.T) {
	server := newAPI(t, http.StatusOK, oneImage)
	source := pngImage(t, 3, 2)
	response, err := NewImageAdapter(server.Client, "google/gemini-nano-banana-3").Edit(t.Context(), &modality.ImageEditRequest{
		Prompt: "Brighter", Image: source, ImageType: "image/png", Mask: pngImage(t, 3, 2, image.Pt(1, 0), image.Pt(2, 1)), ResponseFormat: "b64_json",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Data) != 1 || response.Data[0].B64JSON != "AQID" || response.Data[0].URL != "" {
		t.Errorf("images = %+v", response.Data)
	}
	var sent generateRequest
	if err := json.Unmarshal(server.body, &sent); err != nil {
		t.Fatal(err)
	}
	parts := sent.Contents[0].Parts
	if len(parts) != 3 || parts[1].ImageMetadata.ReferenceType != "BASE_IMAGE" || parts[2].ImageMetadata.ReferenceType != "MASK" ||
		*parts[1].InlineData != (inlineData{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(source)}) {
		t.Fatalf("parts = %+v", parts)
	}
	decoded, _ := base64.StdEncoding.DecodeString(parts[2].InlineData.Data)
	mask, err := png.Decode(bytes.NewReader(decoded))
	if err != nil {
		t.Fatal(err)
	}
	for y := range 2 {
		for x := range 3 {
			edited := image.Pt(x, y) == image.Pt(1, 0) || image.Pt(x, y) == image.Pt(2, 1)
			if white := color.GrayModel.Convert(mask.At(x, y)) == (color.Gray{Y: 0xff}); white != edited {
				t.Errorf("pixel %d,%d: white = %t, want %t", x, y, white, edited)
			}
		}
	}

	if _, err := NewImageAdapter(server.Client, "").Edit(t.Context(), &modality.ImageEditRequest{Image: source, ImageType: "image/png"}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(server.body, []byte("imageMetadata")) {
		t.Errorf("an edit without a mask names the base image: %s", server.body)
	}
}

func TestImageUsage(t *testing.T) {
	split := func(text, images int) modality.ImageTokenCounts {
		return modality.ImageTokenCounts{TextTokens: text, ImageTokens: images}
	}
	for usage, want := range map[string]*modality.ImageUsage{
		`null`: nil,
		`{"promptTokenCount":268,"promptTokensDetails":[{"modality":"TEXT","tokenCount":10},{"modality":"IMAGE","tokenCount":258}],
		  "candidatesTokenCount":1130,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1120}],"thoughtsTokenCount":100,"totalTokenCount":1498}`: {
			InputTokens: 268, InputTokensDetails: split(10, 258), OutputTokens: 1230, OutputTokensDetails: split(110, 1120), TotalTokens: 1498,
		},
		`{"promptTokenCount":10,"candidatesTokenCount":1120,"thoughtsTokenCount":100,"totalTokenCount":1230}`: {
			InputTokens: 10, InputTokensDetails: split(10, 0), OutputTokens: 1220, OutputTokensDetails: split(100, 1120), TotalTokens: 1230,
		},
	} {
		server := newAPI(t, http.StatusOK, strings.TrimSuffix(oneImage, "}")+`,"usageMetadata":`+usage+`}`)
		response, err := NewImageAdapter(server.Client, "google/gemini-nano-banana-3").Generate(t.Context(), &modality.ImageRequest{})
		if err != nil || !reflect.DeepEqual(response.Usage, want) {
			t.Errorf("%s: usage = %+v, %v; want %+v", usage, response, err, want)
		}
	}
	server := newAPI(t, http.StatusOK, strings.TrimSuffix(oneImage, "}")+`,"usageMetadata":{"thoughtsTokenCount":-1}}`)
	if _, err := NewImageAdapter(server.Client, "google/gemini-nano-banana-3").Generate(t.Context(), &modality.ImageRequest{}); codeOf(err) != "provider_invalid_response" {
		t.Errorf("negative usage: %v", err)
	}
}

func TestImageSizes(t *testing.T) {
	for size, want := range map[string]imageConfig{
		"16:9":      {AspectRatio: "16:9"},
		"1024x1024": {AspectRatio: "1:1"},
		"1536x1024": {AspectRatio: "3:2"},
		"1792X1024": {AspectRatio: "16:9"},
		"1024x1792": {AspectRatio: "9:16"},
		"1584x672":  {AspectRatio: "21:9"},
		"512x512":   {AspectRatio: "1:1", Size: "512"},
		"2752x1536": {AspectRatio: "16:9", Size: "2K"},
		"4096x4096": {AspectRatio: "1:1", Size: "4K"},
		"8192x8192": {AspectRatio: "1:1", Size: "8K"},
	} {
		if got, err := newImageConfig(size); err != nil || *got != want {
			t.Errorf("%s = %+v, %v; want %+v", size, got, err, want)
		}
	}
	for _, size := range []string{"", " auto "} {
		if got, err := newImageConfig(size); got != nil || err != nil {
			t.Errorf("%q = %+v, %v", size, got, err)
		}
	}
	for _, size := range []string{"large", "1024", "1024x", "x1024", "0x0", "0x1024", "1024x0", "-1x1", "1000x700", "99999999x99999999", "8192x99999999", "99999999x8192", "1024x1024x1024"} {
		if _, err := newImageConfig(size); codeOf(err) != "unsupported_image_size" {
			t.Errorf("%q: %v", size, err)
		}
	}
}

func TestRefusedImageRequests(t *testing.T) {
	adapter := NewImageAdapter(newAPI(t, http.StatusOK, oneImage).Client, "google/gemini-nano-banana-3")
	for want, req := range map[string]modality.ImageRequest{
		"n_not_supported":          {N: 2},
		"quality_not_supported":    {Quality: "high"},
		"style_not_supported":      {Style: "vivid"},
		"unsupported_image_size":   {Size: "1x7"},
		"unsupported_image_format": {ReferenceImages: []string{"AQID"}},
		"invalid_image_data_uri":   {ReferenceImages: []string{"not base64"}},
	} {
		if _, err := adapter.Generate(t.Context(), &req); codeOf(err) != want {
			t.Errorf("error = %v, want code %s", err, want)
		}
	}
	picture := pngImage(t, 1, 1)
	oversized := pngImage(t, 1, 1)
	copy(oversized[16:24], []byte{0, 1, 0, 0, 0, 1, 0, 0}) // 65536x65536 pixels
	for name, req := range map[string]modality.ImageEditRequest{
		"n_not_supported": {Image: picture, N: 2},
		"invalid_mask":    {Image: picture, Mask: picture},
		"invalid_mask ":   {Image: picture, Mask: []byte("text")},
		"invalid_mask  ":  {Image: picture, Mask: oversized},
		"invalid_mask   ": {Image: picture, Mask: pngImage(t, 9, 9, image.Pt(0, 0))[:60]},
	} {
		if _, err := adapter.Edit(t.Context(), &req); codeOf(err) != string(bytes.TrimSpace([]byte(name))) {
			t.Errorf("error = %v, want code %s", err, name)
		}
	}
}

func TestMissingImages(t *testing.T) {
	for _, test := range []struct {
		name, reply, want string
	}{
		{"refused", `{"candidates":[{"finishReason":"IMAGE_SAFETY"}]}`, "content_filter"},
		{"refused prompt", `{"promptFeedback":{"blockReason":"OTHER"}}`, "content_filter"},
		{"only text", `{"candidates":[{"content":{"parts":[{"text":"I would rather not."}]},"finishReason":"STOP"}]}`, "provider_generation_failed"},
		{"nothing", `{"candidates":[{"finishReason":"NO_IMAGE"}]}`, "provider_generation_failed"},
		{"malformed", `{"candidates":[{"content":{"parts":[{"inlineData":{"data":"@"}}]}}]}`, "provider_invalid_response"},
	} {
		adapter := NewImageAdapter(newAPI(t, http.StatusOK, test.reply).Client, "google/gemini-nano-banana-3")
		if _, err := adapter.Generate(t.Context(), &modality.ImageRequest{Prompt: "x"}); codeOf(err) != test.want {
			t.Errorf("%s: error = %v, want code %s", test.name, err, test.want)
		}
	}
}
