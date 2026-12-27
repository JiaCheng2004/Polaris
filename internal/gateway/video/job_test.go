package video

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/durable/jobs"
	"github.com/JiaCheng2004/Polaris/internal/gateway/capability"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestStatusOfAJob(t *testing.T) {
	g := newGateway(t, nil)
	id := g.started()
	created := g.jobs.only(t).CreatedAt.Unix()

	running := decode[modality.VideoStatus](t, g.get(id), http.StatusOK)
	if running != (modality.VideoStatus{JobID: id, Status: "processing", Progress: 0.5, CreatedAt: created}) {
		t.Errorf("status = %+v", running)
	}
	if model := g.reported().Model; model != "" {
		t.Errorf("asking for the status was reported as a request to %s", model)
	}

	g.provider.says(modality.VideoStatus{Status: "completed", Result: &modality.VideoResult{VideoURL: "https://cdn.example/video", Width: 640}, CompletedAt: 9, ExpiresAt: 99, Error: &modality.VideoError{}})
	for range 2 {
		done := decode[modality.VideoStatus](t, g.get(id), http.StatusOK)
		want := modality.VideoResult{VideoURL: "https://cdn.example/video", Width: 640, DownloadURL: "/v1/videos/" + id + "/content", ContentType: "video/mp4"}
		if done.Status != "completed" || done.Progress != 1 || done.CompletedAt != 9 || done.ExpiresAt != 99 || done.Error != nil || done.Result == nil || *done.Result != want {
			t.Errorf("status = %+v, %+v", done, done.Result)
		}
	}
	if record := g.jobs.only(t); record.State != jobs.JobSucceeded {
		t.Errorf("record = %+v", record)
	}

	// The outcome is known, so nothing is written. This provider has less to say.
	g.jobs.fail["Finish"] = errors.New("the database cannot be written")
	g.provider.says(modality.VideoStatus{Status: "completed"})
	done := decode[modality.VideoStatus](t, g.get(id), http.StatusOK)
	if done.Result == nil || done.Result.DownloadURL == "" || done.CompletedAt < created {
		t.Errorf("status = %+v", done)
	}
}

// How a job ended is in the record, with the reason, and the provider need not be
// asked again.
func TestJobThatFailed(t *testing.T) {
	for name, test := range map[string]struct {
		reason *modality.VideoError
		want   modality.VideoError
	}{
		"with a reason":    {&modality.VideoError{Type: "theirs", Code: "content_filter", Message: "It shows a brand."}, modality.VideoError{Type: "provider_error", Code: "content_filter", Message: "It shows a brand."}},
		"without a reason": {nil, modality.VideoError{Type: "provider_error", Code: "video_job_failed", Message: "The provider did not finish the video and gave no reason."}},
		"with half of one": {&modality.VideoError{Message: "It shows a brand."}, modality.VideoError{Type: "provider_error", Code: "video_job_failed", Message: "It shows a brand."}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, nil)
			id := g.started()
			g.provider.says(modality.VideoStatus{Status: "failed", Error: test.reason, Result: &modality.VideoResult{VideoURL: "https://cdn.example/half"}})
			first, second := g.get(id), g.get(id)
			failed := decode[modality.VideoStatus](t, first, http.StatusOK)
			if failed.Status != "failed" || failed.Error == nil || *failed.Error != test.want || failed.Result != nil || failed.CompletedAt == 0 {
				t.Errorf("status = %+v, %+v", failed, failed.Error)
			}
			if second.Body.String() != first.Body.String() {
				t.Errorf("the second answer differs: %s", second.Body)
			}
			if asked := g.provider.count("status theirs"); asked != 1 {
				t.Errorf("the provider was asked %d times", asked)
			}
			wantError(t, g.content(id), http.StatusConflict, "job_not_ready")
			wantError(t, g.cancel(id), http.StatusConflict, "job_immutable")
		})
	}
}

func TestJobOfUnknownFate(t *testing.T) {
	g := newGateway(t, nil)
	g.provider.generate = func(ctx context.Context, _ *modality.VideoRequest) (*modality.VideoJob, error) {
		return nil, exchange(ctx, brokenOff)
	}
	id := decode[modality.VideoJob](t, g.create(request, "a"), http.StatusAccepted).JobID
	status := decode[modality.VideoStatus](t, g.get(id), http.StatusOK)
	if status.Status != "indeterminate" || status.Error == nil || status.Error.Code != "provider_outcome_unknown" {
		t.Errorf("status = %+v, %+v", status, status.Error)
	}
	wantError(t, g.cancel(id), http.StatusConflict, "job_immutable")
	wantError(t, g.content(id), http.StatusConflict, "job_not_ready")
	if len(g.provider.calls) != 1 {
		t.Errorf("calls = %q", g.provider.calls)
	}
}

// The first outcome that somebody learned stays, even if the provider or a request
// that ran at the same time says something else.
func TestFirstOutcomeStays(t *testing.T) {
	ended := func(state jobs.JobState) func(*jobs.Job) {
		return func(job *jobs.Job) {
			now := time.Now()
			job.State, job.CompletedAt = state, &now
		}
	}
	t.Run("canceled while the provider was asked", func(t *testing.T) {
		g := newGateway(t, nil)
		id := g.started()
		g.provider.status = func(context.Context) (*modality.VideoStatus, error) {
			g.jobs.change(id, ended(jobs.JobCanceled))
			return &modality.VideoStatus{Status: "completed", Result: &modality.VideoResult{VideoURL: "https://cdn.example/video"}}, nil
		}
		if status := decode[modality.VideoStatus](t, g.get(id), http.StatusOK); status.Status != "canceled" || status.Result != nil {
			t.Errorf("status = %+v", status)
		}
	})
	t.Run("completed, and failed later", func(t *testing.T) {
		g := newGateway(t, nil)
		id := g.started()
		g.jobs.change(id, ended(jobs.JobSucceeded))
		g.provider.says(modality.VideoStatus{Status: "failed", Error: &modality.VideoError{Message: "No."}})
		if status := decode[modality.VideoStatus](t, g.get(id), http.StatusOK); status.Status != "completed" || status.Error != nil {
			t.Errorf("status = %+v", status)
		}
	})
	t.Run("completed while it was being canceled", func(t *testing.T) {
		g := newGateway(t, nil)
		id := g.started()
		g.provider.stop = func(context.Context) error {
			g.jobs.change(id, ended(jobs.JobSucceeded))
			return nil
		}
		wantError(t, g.cancel(id), http.StatusConflict, "job_immutable")
	})
	t.Run("completed before the cancellation was recorded", func(t *testing.T) {
		g := newGateway(t, nil)
		id := g.started()
		g.jobs.during = func(method string) {
			if method == "RequestCancellation" {
				g.jobs.change(id, ended(jobs.JobSucceeded))
			}
		}
		wantError(t, g.cancel(id), http.StatusConflict, "job_immutable")
		if g.provider.count("cancel theirs") != 0 {
			t.Error("a finished job was canceled at the provider, which can delete the video")
		}
	})
}

func TestCancellation(t *testing.T) {
	g := newGateway(t, nil)
	id := g.started()
	for range 2 {
		if response := g.cancel(id); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("status = %d: %s", response.Code, response.Body)
		}
	}
	if calls := g.provider.count("cancel theirs"); calls != 1 {
		t.Errorf("the provider was asked %d times", calls)
	}
	if record := g.jobs.only(t); record.State != jobs.JobCanceled || record.CancelRequestedAt == nil {
		t.Errorf("record = %+v", record)
	}
	if status := decode[modality.VideoStatus](t, g.get(id), http.StatusOK); status.Status != "canceled" || status.Error != nil || status.CompletedAt == 0 {
		t.Errorf("status = %+v", status)
	}
	wantError(t, g.content(id), http.StatusConflict, "job_not_ready")
}

func TestRefusedCancellation(t *testing.T) {
	t.Run("by the model", func(t *testing.T) {
		g := newGateway(t, nil)
		job := decode[modality.VideoJob](t, g.create(`{"model":"`+fixed+`","prompt":"A quiet sea","duration":8}`, "a"), http.StatusOK)
		wantError(t, g.cancel(job.JobID), http.StatusConflict, "job_not_cancelable")
		if g.jobs.only(t).CancelRequestedAt != nil {
			t.Error("the record says that the job shall be canceled")
		}
	})
	t.Run("by the provider", func(t *testing.T) {
		g := newGateway(t, nil)
		id := g.started()
		g.provider.stop = func(context.Context) error {
			return apierror.NewError(http.StatusConflict, "conflict_error", "job_immutable", "id", "Too late.")
		}
		wantError(t, g.cancel(id), http.StatusConflict, "job_immutable")
		if record := g.jobs.only(t); record.State != jobs.JobRunning {
			t.Errorf("record = %+v", record)
		}
	})
}

func TestProviderErrorsWhileFollowing(t *testing.T) {
	g := newGateway(t, nil)
	id := g.started()
	g.provider.status = func(ctx context.Context) (*modality.VideoStatus, error) { return nil, exchange(ctx, 503) }
	wantError(t, g.get(id), http.StatusBadGateway, "provider_server_error")
	wantError(t, g.content(id), http.StatusBadGateway, "provider_server_error")
	if !g.providerErrors("provider_error") {
		t.Error("the provider's error is not in the metrics")
	}
	g.provider.status = func(context.Context) (*modality.VideoStatus, error) { return nil, nil }
	wantError(t, g.get(id), http.StatusBadGateway, "provider_invalid_response")
	if record := g.jobs.only(t); record.State != jobs.JobRunning {
		t.Errorf("record = %+v", record)
	}

	ctx, hangUp := context.WithCancel(t.Context())
	g.provider.status = func(ctx context.Context) (*modality.VideoStatus, error) {
		hangUp()
		return nil, ctx.Err()
	}
	if response := g.send(ctx, http.MethodGet, "/v1/videos/"+id, ""); response.Code != 499 || g.providerErrors("client_disconnected") {
		t.Errorf("status = %d after the caller had left", response.Code)
	}
}

// What was learned is recorded even if the caller did not wait for the answer.
func TestOutcomeIsRecordedForACallerWhoHangsUp(t *testing.T) {
	g := newGateway(t, nil)
	id := g.started()
	ctx, hangUp := context.WithCancel(t.Context())
	g.provider.status = func(context.Context) (*modality.VideoStatus, error) {
		hangUp()
		return &modality.VideoStatus{Status: "completed"}, nil
	}
	g.send(ctx, http.MethodGet, "/v1/videos/"+id, "")
	if record := g.jobs.only(t); record.State != jobs.JobSucceeded {
		t.Errorf("record = %+v", record)
	}
}

func TestDatabaseFailuresWhileFollowing(t *testing.T) {
	for method, code := range map[string]string{"Get": "store_unavailable", "Finish": "job_persistence_failed", "RequestCancellation": "job_persistence_failed"} {
		g := newGateway(t, nil)
		id := g.started()
		g.provider.says(modality.VideoStatus{Status: "completed"})
		g.jobs.fail[method] = errors.New("the database is down")
		if method != "Finish" {
			wantError(t, g.cancel(id), http.StatusServiceUnavailable, code)
		}
		if method != "RequestCancellation" {
			wantError(t, g.get(id), http.StatusServiceUnavailable, code)
			wantError(t, g.content(id), http.StatusServiceUnavailable, code)
		}
	}
	g := newGateway(t, nil)
	id := g.started()
	g.jobs.fail["Finish"] = errors.New("the database is down")
	wantError(t, g.cancel(id), http.StatusServiceUnavailable, "job_persistence_failed")
}

func TestCallerWhoHangsUpWhileTheRecordIsRead(t *testing.T) {
	g := newGateway(t, nil)
	id := g.started()
	ctx, hangUp := context.WithCancel(t.Context())
	g.jobs.during = func(string) { hangUp() }
	if response := g.send(ctx, http.MethodGet, "/v1/videos/"+id, ""); response.Code != 499 {
		t.Errorf("status = %d: %s", response.Code, response.Body)
	}
}

// Once a video is finished, its status is known without the provider.
func TestFinishedVideoDuringAnOutageOfTheProvider(t *testing.T) {
	g := newGateway(t, nil)
	id := g.started()
	g.provider.says(modality.VideoStatus{Status: "completed", Result: &modality.VideoResult{VideoURL: "https://cdn.example/video"}})
	decode[modality.VideoStatus](t, g.get(id), http.StatusOK)

	g.provider.status = func(ctx context.Context) (*modality.VideoStatus, error) { return nil, exchange(ctx, 503) }
	status := decode[modality.VideoStatus](t, g.get(id), http.StatusOK)
	want := modality.VideoResult{DownloadURL: "/v1/videos/" + id + "/content", ContentType: "video/mp4"}
	if status.Status != "completed" || status.CompletedAt == 0 || status.Result == nil || *status.Result != want {
		t.Errorf("status = %+v, %+v", status, status.Result)
	}
	if !g.providerErrors("provider_error") {
		t.Error("the provider's error is not in the metrics")
	}
	// The video itself is not here, and it must not look as if it had expired.
	wantError(t, g.content(id), http.StatusBadGateway, "provider_server_error")
}

func TestUnknownJobs(t *testing.T) {
	g := newGateway(t, nil)
	id := g.started()
	unknown := func(id string) {
		t.Helper()
		for _, response := range []int{g.get(id).Code, g.cancel(id).Code, g.content(id).Code} {
			if response != http.StatusNotFound {
				t.Errorf("%q: status = %d, want 404", id, response)
			}
		}
		wantError(t, g.get(id), http.StatusNotFound, "job_not_found")
	}
	key := strings.TrimPrefix(id, idPrefix)
	signed, err := capability.Issue(g.holder.Current().Config.Security.TokenSigning, idPrefix, claims{origin{"replicate", film, "active", "theirs"}, "key"}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{
		"vid_", "x", key, "VID_" + key, idPrefix + strings.ToUpper(key), idPrefix + strings.ReplaceAll(key, "-", ""), idPrefix + "{" + key + "}",
		idPrefix + "6f1c3a52-7a0c-4a43-9d1a-1a2b3c4d5e6f", signed,
	} {
		unknown(id)
	}

	// Jobs of other projects do not exist.
	g.auth.ProjectID = "other"
	unknown(id)
	g.auth.ProjectID = "project"

	g.jobs.change(id, func(job *jobs.Job) { job.Kind = "report.generate" })
	unknown(id)
	g.jobs.change(id, func(job *jobs.Job) { job.Kind, job.CreatedAt = jobKind, time.Now().Add(-lifetime-time.Second) })
	unknown(id)
	g.jobs.change(id, func(job *jobs.Job) { job.CreatedAt = time.Now().Add(-lifetime + time.Minute) })
	decode[modality.VideoStatus](t, g.get(id), http.StatusOK)

	g.jobs.change(id, func(job *jobs.Job) { job.ResultPayload = json.RawMessage(`[]`) })
	wantError(t, g.get(id), http.StatusServiceUnavailable, "job_record_invalid")
}

// Another connection of the same provider can belong to another account, where the
// job does not exist or, worse, is somebody else's.
func TestJobStaysWithItsConnection(t *testing.T) {
	g := newGateway(t, nil)
	id := g.started()
	where := func(change func(*origin)) {
		place := origin{"replicate", film, "active", "theirs"}
		change(&place)
		payload, err := json.Marshal(place)
		if err != nil {
			t.Fatal(err)
		}
		g.jobs.change(id, func(job *jobs.Job) { job.ResultPayload = payload })
	}
	where(func(place *origin) { place.Connection = "retired" })
	decode[modality.VideoStatus](t, g.get(id), http.StatusOK)
	for name, change := range map[string]func(*origin){
		"connection": func(place *origin) { place.Connection = "lost" },
		"model":      func(place *origin) { place.Model = "replicate/acme/gone" },
		"provider":   func(place *origin) { place.Provider = "openai" },
	} {
		where(change)
		for _, response := range []int{g.get(id).Code, g.cancel(id).Code, g.content(id).Code} {
			if response != http.StatusConflict {
				t.Errorf("unknown %s: status = %d, want 409", name, response)
			}
		}
		wantError(t, g.get(id), http.StatusConflict, "job_authority_unavailable")
	}
}

func TestCertificationPolicyAppliesToJobsThatRun(t *testing.T) {
	g := newGateway(t, nil)
	id := g.started()
	strict := *g.holder.Current().Config
	strict.Manifests.Enabled, strict.Manifests.Directory = true, "../../../config/provider-manifests"
	swap(t, g, &strict)
	for operation, response := range map[string]*httptest.ResponseRecorder{
		"videos.create": g.create(request, "b"), "videos.get": g.get(id), "videos.cancel": g.cancel(id), "videos.content": g.content(id),
	} {
		wantError(t, response, http.StatusServiceUnavailable, "provider_operation_ineligible")
		if !strings.Contains(response.Body.String(), `"operation":"`+operation+`"`) {
			t.Errorf("%s: %s", operation, response.Body)
		}
	}
}

func TestWithoutConfiguration(t *testing.T) {
	g := newGateway(t, nil)
	id := g.started()
	g.holder.Swap(&config.Config{}, nil)
	wantError(t, g.create(request, "b"), http.StatusServiceUnavailable, "registry_unavailable")
	wantError(t, g.get(id), http.StatusServiceUnavailable, "registry_unavailable")
}

func TestJobsWithoutADatabase(t *testing.T) {
	g := newGateway(t, evaluation)
	response := g.create(request, "")
	job := decode[modality.VideoJob](t, response, http.StatusOK)
	if !strings.HasPrefix(job.JobID, "vid_") || job.Status != "queued" || job.Model != film {
		t.Errorf("job = %+v", job)
	}
	if status := decode[modality.VideoStatus](t, g.get(job.JobID), http.StatusOK); status != (modality.VideoStatus{JobID: job.JobID, Status: "processing", Progress: 0.5, CreatedAt: 7}) {
		t.Errorf("status = %+v", status)
	}
	g.provider.says(modality.VideoStatus{Status: "failed", Error: &modality.VideoError{Code: "content_filter"}})
	if status := decode[modality.VideoStatus](t, g.get(job.JobID), http.StatusOK); status.Status != "failed" || status.Error.Code != "content_filter" {
		t.Errorf("status = %+v", status)
	}
	g.provider.says(modality.VideoStatus{Status: "completed"})
	if status := decode[modality.VideoStatus](t, g.get(job.JobID), http.StatusOK); status.Result.DownloadURL != "/v1/videos/"+job.JobID+"/content" {
		t.Errorf("status = %+v", status)
	}
	if video := g.content(job.JobID); video.Code != http.StatusOK || video.Body.String() != "a video" {
		t.Errorf("video = %d %s", video.Code, video.Body)
	}
	if response := g.cancel(job.JobID); response.Code != http.StatusNoContent {
		t.Errorf("cancellation = %d %s", response.Code, response.Body)
	}

	for _, id := range []string{"vid_", "vid_6f1c3a52-7a0c-4a43-9d1a-1a2b3c4d5e6f", job.JobID + "x", strings.Replace(job.JobID, "vid_", "flt_", 1)} {
		wantError(t, g.get(id), http.StatusNotFound, "job_not_found")
	}
	g.auth.KeyID = "another"
	wantError(t, g.get(job.JobID), http.StatusForbidden, "job_not_owned")
	wantError(t, g.cancel(job.JobID), http.StatusForbidden, "job_not_owned")

	g.provider.generate = func(ctx context.Context, _ *modality.VideoRequest) (*modality.VideoJob, error) {
		return nil, exchange(ctx, 500)
	}
	wantError(t, g.create(request, ""), http.StatusBadGateway, "provider_server_error")
}

func TestJobsWithoutADatabaseNeedASigningKey(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config, deps *Deps) {
		evaluation(cfg, deps)
		cfg.Security.TokenSigning = config.KeySetConfig{}
	})
	wantError(t, g.create(request, ""), http.StatusServiceUnavailable, "token_signing_unavailable")
	if len(g.provider.calls) != 0 {
		t.Errorf("the provider was called for a job that nobody could follow: %q", g.provider.calls)
	}
}
