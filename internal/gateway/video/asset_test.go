package video

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const chunk = 64 << 10

// finished returns a gateway and a completed job whose video is what download says.
func finished(t *testing.T, adapt func(*config.Config, *Deps), download func() (*modality.VideoAsset, error)) (*gateway, string) {
	t.Helper()
	g := newGateway(t, adapt)
	id := g.started()
	g.provider.says(modality.VideoStatus{Status: "completed"})
	g.provider.download = func(_ context.Context, status *modality.VideoStatus) (*modality.VideoAsset, error) {
		if status.Status != "completed" {
			t.Errorf("the adapter got the status %+v", status)
		}
		return download()
	}
	return g, id
}

func asset(body io.Reader, length int64, contentType string) func() (*modality.VideoAsset, error) {
	return func() (*modality.VideoAsset, error) {
		return &modality.VideoAsset{Body: io.NopCloser(body), ContentLength: length, ContentType: contentType}, nil
	}
}

func TestVideoIsPassedOn(t *testing.T) {
	video := bytes.Repeat([]byte{0x1a, 0x45, 0xdf, 0xa3}, chunk)
	for name, test := range map[string]struct {
		length         int64
		declared, told string
		wantLength     string
	}{
		"length known":     {int64(len(video)), "video/webm; codecs=vp9", "video/webm", "262144"},
		"length unknown":   {-1, "video/mp4", "video/mp4", ""},
		"no type":          {-1, "", "application/octet-stream", ""},
		"dangerous type":   {-1, "text/html", "application/octet-stream", ""},
		"meaningless type": {-1, "video/", "application/octet-stream", ""},
	} {
		t.Run(name, func(t *testing.T) {
			g, id := finished(t, nil, asset(bytes.NewReader(video), test.length, test.declared))
			response := g.content(id)
			if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), video) {
				t.Fatalf("status %d, %d bytes", response.Code, response.Body.Len())
			}
			for header, want := range map[string]string{"Content-Type": test.told, "Content-Length": test.wantLength, "X-Content-Type-Options": "nosniff"} {
				if got := response.Header().Get(header); got != want {
					t.Errorf("%s = %q, want %q", header, got, want)
				}
			}
			if model := g.reported().Model; model != "" {
				t.Errorf("the download was reported as a request to %s", model)
			}
		})
	}
}

func TestVideoThatIsNotThere(t *testing.T) {
	g := newGateway(t, nil)
	id := g.started()
	wantError(t, g.content(id), http.StatusConflict, "job_not_ready")
	g.provider.says(modality.VideoStatus{Status: "completed", ExpiresAt: time.Now().Add(-time.Second).Unix()})
	wantError(t, g.content(id), http.StatusGone, "asset_expired")
	if calls := g.provider.count("download theirs"); calls != 0 {
		t.Errorf("%d downloads", calls)
	}
	g.provider.says(modality.VideoStatus{Status: "completed", ExpiresAt: time.Now().Add(time.Hour).Unix()})
	if response := g.content(id); response.Code != http.StatusOK {
		t.Errorf("status = %d: %s", response.Code, response.Body)
	}
}

// As long as the answer has not begun, the caller gets a proper error.
func TestDownloadThatFailsEarly(t *testing.T) {
	for name, test := range map[string]struct {
		download func() (*modality.VideoAsset, error)
		status   int
		code     string
	}{
		"refused": {func() (*modality.VideoAsset, error) {
			return nil, apierror.NewError(http.StatusGone, "invalid_request_error", "asset_expired", "id", "Gone.")
		}, http.StatusGone, "asset_expired"},
		"no video":           {func() (*modality.VideoAsset, error) { return nil, nil }, http.StatusBadGateway, "provider_invalid_response"},
		"no body":            {func() (*modality.VideoAsset, error) { return &modality.VideoAsset{}, nil }, http.StatusBadGateway, "provider_invalid_response"},
		"empty body":         {asset(strings.NewReader(""), -1, "video/mp4"), http.StatusBadGateway, "provider_invalid_response"},
		"broken body":        {asset(iotestErr{errors.New("reset")}, 100, "video/mp4"), http.StatusBadGateway, "provider_transport_error"},
		"explained failure":  {asset(iotestErr{apierror.InvalidResponse("Too large.")}, 100, "video/mp4"), http.StatusBadGateway, "provider_invalid_response"},
		"deadline of a read": {asset(iotestErr{context.DeadlineExceeded}, 100, "video/mp4"), http.StatusGatewayTimeout, "provider_timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			g, id := finished(t, nil, test.download)
			response := g.content(id)
			wantError(t, response, test.status, test.code)
			if response.Header().Get("X-Content-Type-Options") != "" || response.Header().Get("Content-Length") != "" {
				t.Errorf("the error has the headers of a video: %v", response.Header())
			}
		})
	}
}

type iotestErr struct{ err error }

func (r iotestErr) Read([]byte) (int, error) { return 0, r.err }

// Afterwards only a broken connection tells the caller that the video is not whole.
func TestDownloadThatFailsLate(t *testing.T) {
	first := bytes.Repeat([]byte{1}, chunk)
	for name, download := range map[string]func() (*modality.VideoAsset, error){
		"error, length unknown": func() (*modality.VideoAsset, error) {
			return asset(io.MultiReader(bytes.NewReader(first), iotestErr{io.ErrUnexpectedEOF}), -1, "video/mp4")()
		},
		"too short": func() (*modality.VideoAsset, error) {
			return asset(bytes.NewReader(first), 2*chunk, "video/mp4")()
		},
	} {
		t.Run(name, func(t *testing.T) {
			g, id := finished(t, nil, download)
			server := httptest.NewServer(g.engine)
			defer server.Close()
			response, err := server.Client().Get(server.URL + "/v1/videos/" + id + "/content")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			if received, err := io.ReadAll(response.Body); !errors.Is(err, io.ErrUnexpectedEOF) || len(received) != chunk {
				t.Errorf("received %d bytes, error = %v", len(received), err)
			}
			if !g.providerErrors("provider_error") {
				t.Error("the provider's error is not in the metrics")
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if len(g.errors) != 1 {
				t.Errorf("errors for the access log = %v", g.errors)
			}
		})
	}
}

// inOneGo is a body that would rather write itself.
type inOneGo struct{ io.Reader }

func (r inOneGo) WriteTo(io.Writer) (int64, error) {
	return 0, errors.New("the video was written in one go")
}

// The caller gets the same time for every write, so a video must not be one.
func TestVideoIsWrittenInChunks(t *testing.T) {
	g, id := finished(t, nil, asset(inOneGo{strings.NewReader("a video")}, -1, "video/mp4"))
	if response := g.content(id); response.Code != http.StatusOK || response.Body.String() != "a video" {
		t.Errorf("status = %d: %s", response.Code, response.Body)
	}
}

type brokenWriter struct{ *httptest.ResponseRecorder }

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestCallerWhoTakesNothing(t *testing.T) {
	g, id := finished(t, nil, asset(bytes.NewReader(make([]byte, 3*chunk)), 3*chunk, "video/mp4"))
	func() {
		defer func() {
			if reason := recover(); reason != http.ErrAbortHandler {
				t.Errorf("the handler ended with %v", reason)
			}
		}()
		g.engine.ServeHTTP(brokenWriter{httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, "/v1/videos/"+id+"/content", nil))
	}()
	if g.providerErrors("provider_error") || g.providerErrors("client_disconnected") {
		t.Error("the caller's failure was blamed on the provider")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.errors) != 1 || apierror.From(g.errors[0]).Type != apierror.ClientDisconnected {
		t.Errorf("errors for the access log = %v", g.errors)
	}
}
