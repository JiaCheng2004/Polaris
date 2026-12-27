package replicate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestGenerateUsesTheInputNamesOfTheModel(t *testing.T) {
	everything := modality.VideoRequest{
		Prompt: "p", FirstFrame: "https://example.com/a.png", LastFrame: "https://example.com/b.png",
		Duration: 8, AspectRatio: "16:9", Resolution: "720p", WithAudio: true,
	}
	for name, test := range map[string]struct {
		declared string
		request  modality.VideoRequest
		want     string
	}{
		"Veo": {
			"prompt image last_frame reference_images duration aspect_ratio resolution generate_audio seed", everything,
			`{"aspect_ratio":"16:9","duration":8,"generate_audio":true,"image":"https://example.com/a.png","last_frame":"https://example.com/b.png","prompt":"p","resolution":"720p"}`,
		},
		"Veo without sound": {
			"prompt generate_audio reference_images", modality.VideoRequest{Prompt: "p", ReferenceImages: []string{"https://example.com/a.png"}},
			`{"generate_audio":false,"prompt":"p","reference_images":["https://example.com/a.png"]}`,
		},
		"fixed length": {
			"prompt first_frame_image prompt_optimizer", modality.VideoRequest{Prompt: "p", FirstFrame: "https://example.com/a.png", Duration: 6},
			`{"first_frame_image":"https://example.com/a.png","prompt":"p"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := newAPI(t, test.declared)
			test.request.Model = "replicate/owner/model"
			job, err := api.adapter.Generate(t.Context(), &test.request)
			if err != nil || *job != (modality.VideoJob{JobID: "p1", Status: "queued", Model: "replicate/owner/model"}) {
				t.Fatalf("Generate() = %+v, %v", job, err)
			}
			want := []string{"Bearer token GET /models/owner/model ", `Bearer token POST /models/owner/model/predictions {"input":` + test.want + `}`}
			if !slices.Equal(api.requests, want) {
				t.Fatalf("requests = %q\nwant       %q", api.requests, want)
			}
		})
	}
}

func TestInputsThatTheModelLacksAreRefused(t *testing.T) {
	for field, request := range map[string]modality.VideoRequest{
		"first_frame":      {FirstFrame: "a"},
		"last_frame":       {LastFrame: "a"},
		"reference_images": {ReferenceImages: []string{"a"}},
		"reference_videos": {ReferenceVideos: []string{"a"}},
		"audio":            {Audio: "a"},
		"aspect_ratio":     {AspectRatio: "9:16"},
		"resolution":       {Resolution: "720p"},
		"with_audio":       {WithAudio: true},
	} {
		api := newAPI(t, "prompt duration")
		_, err := api.adapter.Generate(t.Context(), &request)
		if got := apierror.From(err); got.Code != field+"_not_supported" || got.Param != field || got.Class() != apierror.ClassFinal || len(api.requests) != 1 {
			t.Errorf("%s: error = %+v after %q", field, got, api.requests)
		}
	}
	if _, err := newAPI(t, "text").adapter.Generate(t.Context(), &modality.VideoRequest{Prompt: "p"}); codeOf(err) != "prompt_not_supported" {
		t.Errorf("model without a prompt: error = %v", err)
	}
}

func TestSchemaIsReadOnceInAWhile(t *testing.T) {
	api := newAPI(t, "prompt")
	generate := func() {
		t.Helper()
		if _, err := api.adapter.Generate(t.Context(), &modality.VideoRequest{Prompt: "p"}); err != nil {
			t.Fatal(err)
		}
	}
	generate()
	generate()
	if got := len(api.requests); got != 3 {
		t.Fatalf("%d requests for two jobs: %q", got, api.requests)
	}
	api.adapter.schema.expires = time.Now()
	generate()
	if got := len(api.requests); got != 5 {
		t.Fatalf("an expired schema was not read again: %q", api.requests)
	}
}

func TestFailuresOfGenerate(t *testing.T) {
	schema := schemaOf("prompt")
	for name, test := range map[string]struct {
		schemaStatus int
		schema       string
		status       int
		answer       string
		code         string
		class        apierror.Class
		exposure     execution.Exposure
	}{
		// Until the prediction is requested, there is no doubt that no job exists.
		"unknown model":        {schemaStatus: 404, schema: `{"detail":"Not found."}`, code: "provider_model_unavailable", class: apierror.ClassAccount, exposure: execution.Unsent},
		"schema unavailable":   {schemaStatus: 503, schema: `{}`, code: "provider_server_error", class: apierror.ClassTransient, exposure: execution.Unsent},
		"schema lost":          {schemaStatus: 504, schema: `{}`, code: "provider_server_error", class: apierror.ClassTransient, exposure: execution.Unsent},
		"model without schema": {schemaStatus: 200, schema: `{"latest_version":null}`, code: "provider_invalid_response", class: apierror.ClassTransient, exposure: execution.Unsent},
		"refused input":        {schemaStatus: 200, schema: schema, status: 422, answer: `{"detail":"- input: prompt is too long","title":"Input validation failed","status":422}`, code: "provider_bad_request", class: apierror.ClassFinal, exposure: execution.Refused},
		"no credit":            {schemaStatus: 200, schema: schema, status: 402, answer: `{"detail":"Insufficient credit"}`, code: "quota_exceeded", class: apierror.ClassAccount, exposure: execution.Refused},
		"failure":              {schemaStatus: 200, schema: schema, status: 500, answer: `oops`, code: "provider_server_error", class: apierror.ClassTransient, exposure: execution.Refused},
		"no ID":                {schemaStatus: 200, schema: schema, status: 201, answer: `{"status":"starting"}`, code: "provider_invalid_response", class: apierror.ClassTransient, exposure: execution.Exposed},
	} {
		t.Run(name, func(t *testing.T) {
			api := newAPI(t, "")
			api.answers = map[string]answer{
				"GET /models/owner/model":              {test.schemaStatus, test.schema},
				"POST /models/owner/model/predictions": {test.status, test.answer},
			}
			var calls execution.Calls
			_, err := api.adapter.Generate(calls.Follow(execution.WithModel(t.Context(), "replicate/owner/model")), &modality.VideoRequest{Prompt: "p"})
			if got := apierror.From(err); got.Code != test.code || got.Class() != test.class {
				t.Fatalf("Generate() error = %+v, class %v", got, got.Class())
			}
			if got := calls.Exposure(); got != test.exposure {
				t.Errorf("exposure = %v, want %v", got, test.exposure)
			}
		})
	}
	for _, model := range []string{"replicate/video-01", "replicate/a/b/c", "replicate//b"} {
		adapter := NewVideoAdapter(NewClient(config.ProviderConfig{}), model)
		if _, err := adapter.Generate(t.Context(), &modality.VideoRequest{Prompt: "p"}); codeOf(err) != "provider_misconfigured" {
			t.Errorf("%s: error = %v", model, err)
		}
	}
}

func TestStatus(t *testing.T) {
	const times = `"created_at":"2026-04-22T00:00:00.5Z","completed_at":"2026-04-22T00:01:00Z"`
	const created, completed = 1776816000, 1776816060
	for name, test := range map[string]struct {
		answer string
		want   modality.VideoStatus
	}{
		"waiting":       {`{"status":"starting","created_at":"2026-04-22T00:00:00Z","completed_at":null}`, modality.VideoStatus{Status: "queued", CreatedAt: created}},
		"running":       {`{"status":"processing"}`, modality.VideoStatus{Status: "processing"}},
		"unknown state": {`{"status":"queued-for-hardware"}`, modality.VideoStatus{Status: "processing"}},
		"finished": {
			`{"status":"succeeded","output":"https://replicate.delivery/a/video.webm?x=1",` + times + `}`,
			modality.VideoStatus{Status: "completed", CreatedAt: created, CompletedAt: completed, ExpiresAt: completed + 3600, Result: &modality.VideoResult{VideoURL: "https://replicate.delivery/a/video.webm?x=1", ContentType: "video/webm"}},
		},
		"finished with a list": {
			`{"status":"succeeded","output":["log",{"thumbnail":"x","video":"https://replicate.delivery/a.mov"}]}`,
			modality.VideoStatus{Status: "completed", Result: &modality.VideoResult{VideoURL: "https://replicate.delivery/a.mov", ContentType: "video/quicktime"}},
		},
		"output removed": {
			`{"status":"succeeded","output":null,"data_removed":true,` + times + `}`,
			modality.VideoStatus{Status: "completed", CreatedAt: created, CompletedAt: completed, ExpiresAt: completed + 3600},
		},
		"without a video": {
			`{"status":"succeeded","output":{"text":"done"}}`,
			modality.VideoStatus{Status: "failed", Error: &modality.VideoError{Type: "provider_error", Code: "video_generation_failed", Message: "The model finished without a video."}},
		},
		"failed": {
			`{"status":"failed","error":"The input was flagged as sensitive."}`,
			modality.VideoStatus{Status: "failed", Error: &modality.VideoError{Type: "provider_error", Code: "video_generation_failed", Message: "The input was flagged as sensitive."}},
		},
		"failed with an object": {
			`{"status":"failed","error":{"code":"E005"}}`,
			modality.VideoStatus{Status: "failed", Error: &modality.VideoError{Type: "provider_error", Code: "video_generation_failed", Message: "The model failed to generate the video."}},
		},
		"aborted": {
			`{"status":"aborted"}`,
			modality.VideoStatus{Status: "failed", Error: &modality.VideoError{Type: "provider_error", Code: "deadline_exceeded", Message: "The job did not start in time."}},
		},
		"canceled": {`{"status":"canceled"}`, modality.VideoStatus{Status: "canceled"}},
	} {
		t.Run(name, func(t *testing.T) {
			api := newAPI(t, "")
			api.answers = map[string]answer{"GET /predictions/p1": {200, `{"id":"p1",` + test.answer[1:]}}
			test.want.JobID = "p1"
			if got, err := api.adapter.GetStatus(t.Context(), "p1"); err != nil || !reflect.DeepEqual(got, &test.want) {
				t.Fatalf("GetStatus() = %+v, error %+v, %v", got, got.Error, err)
			}
		})
	}
}

func TestFailuresOfStatusAndCancel(t *testing.T) {
	for name, test := range map[string]struct {
		answer       answer
		statusCode   string
		cancellation string
	}{
		"unknown":  {answer{404, `{"detail":"The requested resource could not be found.","status":404}`}, "job_not_found", "job_not_found"},
		"another":  {answer{200, `{"id":"p2","status":"starting"}`}, "provider_invalid_response", "provider_invalid_response"},
		"rejected": {answer{401, `{"detail":"Incorrect authentication token"}`}, "provider_auth_failed", "provider_auth_failed"},
		"finished": {answer{200, `{"id":"p1","status":"succeeded","output":"https://replicate.delivery/a.mp4"}`}, "", "job_immutable"},
		"failed":   {answer{200, `{"id":"p1","status":"failed"}`}, "", "job_immutable"},
		"stopping": {answer{200, `{"id":"p1","status":"processing"}`}, "", ""},
		"stopped":  {answer{200, `{"id":"p1","status":"canceled"}`}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			api := newAPI(t, "")
			api.answers = map[string]answer{"GET /predictions/p1": test.answer, "POST /predictions/p1/cancel": test.answer}
			if _, err := api.adapter.GetStatus(t.Context(), "p1"); codeOf(err) != test.statusCode {
				t.Errorf("GetStatus() error = %v", err)
			}
			if err := api.adapter.Cancel(t.Context(), "p1"); codeOf(err) != test.cancellation {
				t.Errorf("Cancel() error = %v", err)
			}
		})
	}
}

func TestDownload(t *testing.T) {
	const video = "\x1a\x45\xdf\xa3\x93\x42\x82\x88matroska"
	api := newAPI(t, "")
	status := &modality.VideoStatus{Result: &modality.VideoResult{VideoURL: "https://cdn.replicate.delivery/video.webm", ContentType: "video/webm"}}
	for name, test := range map[string]struct {
		status  int
		content string
		err     error
		code    string
	}{
		"video":        {status: 200, content: video},
		"expired":      {status: 404, code: "asset_expired"},
		"gone":         {status: 410, code: "asset_expired"},
		"forbidden":    {status: 403, code: "provider_auth_failed"},
		"unavailable":  {status: 503, code: "provider_server_error"},
		"not a video":  {status: 200, content: "<!doctype html><title>Error</title>", code: "provider_media_type_invalid"},
		"disconnected": {err: errors.New("connection reset"), code: "provider_transport_error"},
	} {
		t.Run(name, func(t *testing.T) {
			api.adapter.client.files = fileServer(func(req *http.Request) (*http.Response, error) {
				if req.Header.Get("Authorization") != "Bearer token" || req.URL.String() != status.Result.VideoURL {
					t.Errorf("request for %s with %q", req.URL, req.Header)
				}
				if test.err != nil {
					return nil, test.err
				}
				return &http.Response{StatusCode: test.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(test.content)), ContentLength: -1}, nil
			})
			asset, err := api.adapter.Download(t.Context(), "p1", status)
			if codeOf(err) != test.code {
				t.Fatalf("Download() error = %v", err)
			}
			if err != nil {
				return
			}
			content, err := io.ReadAll(asset.Body)
			if err != nil || string(content) != video || asset.ContentType != "video/webm" {
				t.Fatalf("asset = %+v with content %q, %v", asset, content, err)
			}
			if err := asset.Body.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
	if _, err := api.adapter.Download(t.Context(), "p1", &modality.VideoStatus{Status: "completed"}); codeOf(err) != "asset_expired" {
		t.Errorf("removed output: error = %v", err)
	}
}

// The request carries the API token.
func TestFilesAreOnlyRequestedFromReplicate(t *testing.T) {
	client := NewClient(config.ProviderConfig{APIKey: "token", Timeout: time.Second})
	for _, location := range []string{
		"http://replicate.delivery/video", "https://replicate.delivery:8443/video", "https://user:secret@replicate.delivery/video",
		"https://replicate.delivery.example.com/video", "https://notreplicate.delivery/video", "https://127.0.0.1/video", "https://bad host/", "",
	} {
		if _, err := client.openFile(t.Context(), location); codeOf(err) != "provider_asset_url_invalid" {
			t.Errorf("%s: error = %v", location, err)
		}
	}
	interrupted, cancel := context.WithCancel(t.Context())
	cancel()
	for _, location := range []string{"https://replicate.delivery/video", "https://CDN.replicate.delivery.:443/video?signature=a"} {
		if _, err := client.openFile(interrupted, location); codeOf(err) == "provider_asset_url_invalid" || err == nil {
			t.Errorf("%s: error = %v", location, err)
		}
	}
}

func codeOf(err error) string {
	if err == nil {
		return ""
	}
	return apierror.From(err).Code
}

type answer struct {
	status int
	body   string
}

type api struct {
	adapter  *VideoAdapter
	answers  map[string]answer
	requests []string
}

// newAPI serves a model with the given inputs, which accepts every prediction.
func newAPI(t *testing.T, inputs string) *api {
	t.Helper()
	served := &api{answers: map[string]answer{
		"GET /models/owner/model":              {http.StatusOK, schemaOf(inputs)},
		"POST /models/owner/model/predictions": {http.StatusCreated, `{"id":"p1","status":"starting","output":null,"created_at":"2026-04-22T00:00:00Z"}`},
	}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		served.requests = append(served.requests, r.Header.Get("Authorization")+" "+r.Method+" "+r.URL.Path+" "+string(body))
		answer, known := served.answers[r.Method+" "+r.URL.Path]
		if !known {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
	}))
	t.Cleanup(server.Close)
	served.adapter = NewVideoAdapter(NewClient(config.ProviderConfig{APIKey: " token ", BaseURL: server.URL, Timeout: time.Minute}), "replicate/owner/model")
	return served
}

func schemaOf(inputs string) string {
	properties := map[string]any{}
	for name := range strings.FieldsSeq(inputs) {
		properties[name] = map[string]string{"type": "string"}
	}
	encoded, _ := json.Marshal(properties)
	return `{"owner":"owner","name":"model","latest_version":{"id":"hidden","openapi_schema":{"components":{"schemas":{"Input":{"type":"object","properties":` + string(encoded) + `}}}}}}`
}

type fileServer func(*http.Request) (*http.Response, error)

func (s fileServer) Do(req *http.Request) (*http.Response, error) { return s(req) }
