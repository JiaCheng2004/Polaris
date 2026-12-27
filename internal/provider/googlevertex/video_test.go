package googlevertex

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/remotemedia"
	"github.com/JiaCheng2004/Polaris/internal/tempfile"
	"golang.org/x/oauth2"
)

const (
	models = "/v1/projects/project/locations/us-central1/publishers/google/models/"
	jobID  = "projects/project/locations/us-central1/publishers/google/models/veo-3.1-generate-001/operations/1"
)

func TestGenerate(t *testing.T) {
	const video = `{"name":"` + jobID + `","done":true,"response":{"videos":[{"bytesBase64Encoded":"AAAA","mimeType":"video/mp4"}]}}`
	adapter, requests := serve(t, http.StatusOK, video)
	adapter.media = imageServer(func(*http.Request) (string, string) { return "image/jpeg", "jpeg" })

	job, err := adapter.Generate(t.Context(), &modality.VideoRequest{
		Model: "google-vertex/veo-3.1-generate-001", Prompt: "A paper lantern", Duration: 8, AspectRatio: "16:9", Resolution: "720p",
		FirstFrame: "https://example.com/frame", LastFrame: "data:image/png;base64,Zm9v", WithAudio: true,
	})
	if err != nil || *job != (modality.VideoJob{JobID: jobID, Status: "queued", Model: "google-vertex/veo-3.1-generate-001"}) {
		t.Fatalf("Generate() = %+v, %v", job, err)
	}
	if _, err := adapter.Generate(t.Context(), &modality.VideoRequest{Prompt: "A paper lantern"}); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.Generate(t.Context(), &modality.VideoRequest{Prompt: "A paper lantern", ReferenceImages: []string{"data:image/png;base64,YQ==", "https://example.com/b"}}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`Bearer token ` + models + `veo-3.1-generate-001:predictLongRunning {"instances":[{"prompt":"A paper lantern",` +
			`"image":{"mimeType":"image/jpeg","bytesBase64Encoded":"anBlZw=="},"lastFrame":{"mimeType":"image/png","bytesBase64Encoded":"Zm9v"}}],` +
			`"parameters":{"durationSeconds":8,"aspectRatio":"16:9","resolution":"720p","generateAudio":true,"sampleCount":1}}`,
		// Google generates sound unless told otherwise, and charges for it.
		`Bearer token ` + models + `veo-3.1-generate-001:predictLongRunning {"instances":[{"prompt":"A paper lantern"}],` +
			`"parameters":{"generateAudio":false,"sampleCount":1}}`,
		`Bearer token ` + models + `veo-3.1-generate-001:predictLongRunning {"instances":[{"prompt":"A paper lantern","referenceImages":[` +
			`{"image":{"mimeType":"image/png","bytesBase64Encoded":"YQ=="},"referenceType":"asset"},` +
			`{"image":{"mimeType":"image/jpeg","bytesBase64Encoded":"anBlZw=="},"referenceType":"asset"}]}],` +
			`"parameters":{"generateAudio":false,"sampleCount":1}}`,
	}
	if len(*requests) != len(want) {
		t.Fatalf("requests = %q", *requests)
	}
	for i, request := range *requests {
		if request != want[i] {
			t.Errorf("request = %s\nwant      %s", request, want[i])
		}
	}
}

// Circuits know the provider by its name in the configuration.
func TestRequestsCountForTheProvider(t *testing.T) {
	adapter, requests := serve(t, http.StatusOK, "{}")
	ctx, gate := executiontest.Record(t.Context())
	gate.Refusal = errors.New("the circuit is open")
	_, err := adapter.Generate(ctx, &modality.VideoRequest{Prompt: "A paper lantern"})
	if events := gate.Events(); err == nil || len(*requests) > 0 || len(events) != 1 || events[0] != "admit google-vertex " {
		t.Errorf("events = %q, requests = %q, error = %v", events, *requests, err)
	}
}

func TestImages(t *testing.T) {
	const png = "\x89PNG\r\n\x1a\n"
	images := remotemedia.NewImages(imageServer(func(req *http.Request) (string, string) {
		return "", map[string]string{"/png": png, "/gif": "GIF89a"}[req.URL.Path]
	}), maxImageBytes)
	for reference, want := range map[string]image{
		"":                                 {},
		" https://example.com/png ":        {MediaType: "image/png", Content: base64.StdEncoding.EncodeToString([]byte(png))},
		"data:image/jpeg;base64,Zm9v":      {MediaType: "image/jpeg", Content: "Zm9v"},
		"iVBORw0KGgo=":                     {MediaType: "image/png", Content: "iVBORw0KGgo="},
		"/9j/4AAQSkZJRgABAQAAAQABAAD/2wBD": {MediaType: "image/jpeg", Content: "/9j/4AAQSkZJRgABAQAAAQABAAD/2wBD"},
	} {
		got, err := loadImage(t.Context(), images, reference, "first_frame")
		if err != nil {
			t.Fatalf("%s: %v", reference, err)
		}
		if got == nil {
			got = &image{}
		}
		if *got != want {
			t.Errorf("%s: image = %+v", reference, got)
		}
	}
	for reference, code := range map[string]string{
		"gs://bucket/frame.png":           "media_unavailable",
		"https://example.com/gif":         "unsupported_image_format",
		"data:image/webp;base64,Zm9v":     "unsupported_image_format",
		"not base64":                      "invalid_image_data_uri",
		"ftp://example.com/png":           "media_unavailable",
		"https://example.com/unreachable": "media_unavailable",
	} {
		_, err := loadImage(t.Context(), images, reference, "last_frame")
		if got := apierror.From(err); err == nil || got.Code != code || got.Param != "last_frame" || got.Status != http.StatusBadRequest {
			t.Errorf("%s: error = %+v", reference, got)
		}
	}
}

func TestFailuresOfGenerate(t *testing.T) {
	for name, test := range map[string]struct {
		status int
		answer string
		code   string
	}{
		"malformed":         {http.StatusOK, `{`, "provider_invalid_response"},
		"no operation name": {http.StatusOK, `{}`, "provider_invalid_response"},
		"refused":           {http.StatusBadRequest, `{"error":{"code":400,"message":"Bad duration.","status":"INVALID_ARGUMENT"}}`, "invalid_argument"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, gate := executiontest.Record(t.Context())
			adapter, _ := serve(t, test.status, test.answer)
			_, err := adapter.Generate(ctx, &modality.VideoRequest{Prompt: "A paper lantern"})
			if got := apierror.From(err); got.Code != test.code {
				t.Fatalf("Generate() error = %+v", got)
			}
			if got := apierror.From(lastOutcome(t, gate).Err); got.Code != test.code {
				t.Fatalf("the provider's attempt ended with %+v", got)
			}
		})
	}
	adapter, requests := serve(t, http.StatusOK, `{}`)
	for code, refused := range map[string][]*modality.VideoRequest{
		"unsupported_image_format":       {{FirstFrame: "data:text/plain,a"}, {LastFrame: "data:text/plain,a"}, {ReferenceImages: []string{"data:text/plain,a"}}},
		"reference_videos_not_supported": {{ReferenceVideos: []string{"https://example.com/a"}}},
		"audio_not_supported":            {{Audio: "https://example.com/a"}},
	} {
		for _, req := range refused {
			if _, err := adapter.Generate(t.Context(), req); codeOf(err) != code || len(*requests) != 0 {
				t.Fatalf("Generate(%+v) error = %v after %d requests", req, err, len(*requests))
			}
		}
	}
}

func TestStatusAndDownload(t *testing.T) {
	directory := t.TempDir()
	t.Setenv("TMPDIR", directory)
	ctx, gate := executiontest.Record(t.Context())
	adapter, requests := serve(t, http.StatusOK, `{"name":"`+jobID+`","done":true,"response":{"videos":[{"mimeType":"video/webm","bytesBase64Encoded":"dmlkZW8="}]}}`)

	status, err := adapter.GetStatus(ctx, jobID)
	if err != nil || status.JobID != jobID || status.Status != "completed" {
		t.Fatalf("GetStatus() = %+v, %v", status, err)
	}
	if want := `Bearer token ` + models + `veo-3.1-generate-001:fetchPredictOperation {"operationName":"` + jobID + `"}`; (*requests)[0] != want {
		t.Fatalf("request = %s", (*requests)[0])
	}

	ctx, cancel := context.WithCancel(ctx)
	asset, err := adapter.Download(ctx, jobID, status)
	if err != nil {
		t.Fatal(err)
	}
	// The provider has done its part, so the request to it is over: one for the
	// token, one for the status, one for the video.
	if outcomes := gate.Outcomes(); len(outcomes) != 3 || outcomes[2].Err != nil || outcomes[2].Local {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	cancel()
	content, err := io.ReadAll(asset.Body)
	if err != nil || string(content) != "video" || asset.ContentLength != 5 || asset.ContentType != "video/webm" {
		t.Fatalf("asset = %+v with content %q, %v", asset, content, err)
	}
	if err := asset.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(directory); err != nil || len(left) != 0 {
		t.Fatalf("files left: %v, %v", left, err)
	}
}

func TestFailuresOfStatusAndDownload(t *testing.T) {
	directory := t.TempDir()
	t.Setenv("TMPDIR", directory)
	for name, test := range map[string]struct {
		status      int
		answer      string
		statusCode  string
		contentCode string
	}{
		"unknown job":     {http.StatusNotFound, `{"error":{"code":404,"message":"Operation not found.","status":"NOT_FOUND"}}`, "job_not_found", "job_not_found"},
		"refused":         {http.StatusForbidden, `{"error":{"code":403,"message":"No access.","status":"PERMISSION_DENIED"}}`, "provider_auth_failed", "provider_auth_failed"},
		"another job":     {http.StatusOK, `{"name":"other","done":true}`, "provider_invalid_response", "provider_invalid_response"},
		"without a video": {http.StatusOK, `{"name":"` + jobID + `","done":true}`, "", "provider_invalid_response"},
		"empty video":     {http.StatusOK, `{"name":"` + jobID + `","done":true,"response":{"videos":[{"bytesBase64Encoded":""}]}}`, "", "provider_invalid_response"},
		"broken video":    {http.StatusOK, `{"name":"` + jobID + `","done":true,"response":{"videos":[{"bytesBase64Encoded":"AAAA!"}]}}`, "", "provider_invalid_response"},
	} {
		t.Run(name, func(t *testing.T) {
			adapter, _ := serve(t, test.status, test.answer)
			if _, err := adapter.GetStatus(t.Context(), jobID); codeOf(err) != test.statusCode {
				t.Errorf("GetStatus() error = %v", err)
			}
			if _, err := adapter.Download(t.Context(), jobID, nil); codeOf(err) != test.contentCode {
				t.Errorf("Download() error = %v", err)
			}
		})
	}
	if left, err := os.ReadDir(directory); err != nil || len(left) != 0 {
		t.Fatalf("files left: %v, %v", left, err)
	}
}

func TestFullDiskIsNotTheProvidersFault(t *testing.T) {
	ctx, gate := executiontest.Record(t.Context())
	adapter, _ := serve(t, http.StatusOK, `{"name":"`+jobID+`","done":true,"response":{"videos":[{"bytesBase64Encoded":"AAAA"}]}}`)
	full, err := tempfile.New()
	if err != nil {
		t.Fatal(err)
	}
	_ = full.Close() // so that it takes nothing any more
	var local *tempfile.Error
	if _, err := adapter.fetchOperation(ctx, jobID, full); !errors.As(err, &local) {
		t.Fatalf("fetchOperation() error = %v", err)
	}
	if last := lastOutcome(t, gate); last.Err != nil {
		t.Fatalf("the provider was blamed: %v", last.Err)
	}

	t.Setenv("TMPDIR", t.TempDir()+"/missing")
	if _, err := adapter.Download(t.Context(), jobID, nil); !errors.As(err, &local) {
		t.Fatalf("Download() error = %v", err)
	}
}

func TestJobsCannotBeCancelled(t *testing.T) {
	if err := new(VideoAdapter).Cancel(t.Context(), jobID); codeOf(err) != "job_not_cancelable" {
		t.Fatalf("Cancel() error = %v", err)
	}
}

func TestAddress(t *testing.T) {
	for location, want := range map[string]string{
		"us-central1": "https://us-central1-aiplatform.googleapis.com",
		"global":      "https://aiplatform.googleapis.com",
	} {
		client := newClient(config.ProviderConfig{Location: location}, nil)
		if got := client.BaseURL(); got != want {
			t.Errorf("%s: base URL = %s", location, got)
		}
	}
}

func codeOf(err error) string {
	if err == nil {
		return ""
	}
	return apierror.From(err).Code
}

// serve returns an adapter whose requests all get the same answer.
func serve(t *testing.T, status int, answer string) (*VideoAdapter, *[]string) {
	t.Helper()
	requests := new([]string)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*requests = append(*requests, r.Header.Get("Authorization")+" "+r.URL.Path+" "+string(body))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	client := newClient(config.ProviderConfig{BaseURL: server.URL, ProjectID: "project", Location: "us-central1", Timeout: time.Minute}, issuing(func() (*oauth2.Token, error) {
		return &oauth2.Token{AccessToken: "token"}, nil
	}))
	return NewVideoAdapter(client, "google-vertex/veo-3.1-generate-001", nil), requests
}

func lastOutcome(t *testing.T, gate *executiontest.Gate) execution.Outcome {
	t.Helper()
	outcomes := gate.Outcomes()
	if len(outcomes) == 0 {
		t.Fatal("no attempt was made")
	}
	return outcomes[len(outcomes)-1]
}

// imageServer answers requests for images with a media type and content.
type imageServer func(*http.Request) (mediaType, content string)

func (s imageServer) Do(req *http.Request) (*http.Response, error) {
	mediaType, content := s(req)
	if content == "" || req.URL.Scheme != "https" {
		return nil, errors.New("unreachable")
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {mediaType}},
		Body:       io.NopCloser(strings.NewReader(content)),
	}, nil
}
