package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestFilesUploadListContentAndDelete(t *testing.T) {
	cfg := testConfig(t)
	defaultCfg := config.Default()
	cfg.Files = defaultCfg.Files
	cfg.Files.Enabled = true
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "20/min",
		AllowedModels: []string{"*"},
	}}
	engine := newGateway(t, Dependencies{Config: cfg})

	body, contentType := multipartFileBody(t, "file", "note.txt", "text/plain", []byte("hello files"))
	req := httptest.NewRequest(http.MethodPost, "/v1/files", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", contentType)
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected upload 200, got %d body=%s", res.Code, res.Body.String())
	}
	var uploaded struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Bytes   int64  `json:"bytes"`
		Polaris struct {
			Sha256     string `json:"sha256"`
			MimeType   string `json:"mime_type"`
			ProjectID  string `json:"project_id"`
			ContentURL string `json:"content_url"`
		} `json:"polaris"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &uploaded); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	if !strings.HasPrefix(uploaded.ID, "pl_file_") || uploaded.Object != "file" || uploaded.Bytes != int64(len("hello files")) {
		t.Fatalf("unexpected upload response %#v", uploaded)
	}
	if uploaded.Polaris.MimeType != "text/plain" || uploaded.Polaris.ProjectID != "legacy-default" || uploaded.Polaris.ContentURL == "" {
		t.Fatalf("unexpected polaris metadata %#v", uploaded.Polaris)
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/files", nil)
	req.Header.Set("Authorization", "Bearer secret")
	res = httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), uploaded.ID) {
		t.Fatalf("expected list to include file, got %d body=%s", res.Code, res.Body.String())
	}

	parsedURL, err := url.Parse(uploaded.Polaris.ContentURL)
	if err != nil {
		t.Fatalf("parse content_url: %v", err)
	}
	req = httptest.NewRequest(http.MethodGet, parsedURL.RequestURI(), nil)
	req.Header.Set("Authorization", "Bearer secret")
	res = httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK || res.Body.String() != "hello files" {
		t.Fatalf("expected content bytes, got %d body=%s", res.Code, res.Body.String())
	}
	if got := res.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") {
		t.Fatalf("content disposition = %q, want attachment", got)
	}
	if got := res.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("x-content-type-options = %q", got)
	}
	if got := res.Header().Get("Content-Security-Policy"); !strings.Contains(got, "default-src 'none'") {
		t.Fatalf("content security policy = %q", got)
	}
	if got := res.Header().Get("Content-Digest"); !strings.HasPrefix(got, "sha-256=:") {
		t.Fatalf("content digest = %q", got)
	}

	req = httptest.NewRequest(http.MethodDelete, "/v1/files/"+uploaded.ID, nil)
	req.Header.Set("Authorization", "Bearer secret")
	res = httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusNoContent {
		t.Fatalf("expected delete 204, got %d body=%s", res.Code, res.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/v1/files/"+uploaded.ID, nil)
	req.Header.Set("Authorization", "Bearer secret")
	res = httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusNotFound {
		t.Fatalf("expected get deleted 404, got %d body=%s", res.Code, res.Body.String())
	}
}

func TestFilesContentRefusesDamagedObject(t *testing.T) {
	cfg := testConfig(t)
	defaultCfg := config.Default()
	cfg.Files = defaultCfg.Files
	cfg.Files.Enabled = true
	cfg.Files.Storage.BlobStore = "disk"
	cfg.Files.Storage.DiskPath = t.TempDir()
	cfg.Files.Storage.InlineMaxBytes = 1
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name: "test-key", KeyHash: middleware.HashAPIKey("secret"), RateLimit: "20/min", AllowedModels: []string{"*"},
	}}
	engine := newGateway(t, Dependencies{Config: cfg})

	payload := []byte("hello blob")
	body, contentType := multipartFileBody(t, "file", "blob.txt", "text/plain", payload)
	request := httptest.NewRequest(http.MethodPost, "/v1/files", body)
	request.Header.Set("Authorization", "Bearer secret")
	request.Header.Set("Content-Type", contentType)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("upload status = %d body=%s", response.Code, response.Body.String())
	}
	var uploaded struct {
		ID      string `json:"id"`
		Polaris struct {
			Sha256     string `json:"sha256"`
			ProjectID  string `json:"project_id"`
			ContentURL string `json:"content_url"`
		} `json:"polaris"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &uploaded); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	projectDigest := sha256.Sum256([]byte(uploaded.Polaris.ProjectID))
	key := "projects/" + hex.EncodeToString(projectDigest[:16]) + "/files/" + uploaded.ID + "/sha256/" + uploaded.Polaris.Sha256[:2] + "/" + uploaded.Polaris.Sha256
	path := filepath.Join(cfg.Files.Storage.DiskPath, filepath.FromSlash(key))
	if err := os.WriteFile(path, []byte("HELLO BLOB"), 0o600); err != nil {
		t.Fatalf("corrupt blob fixture: %v", err)
	}

	contentURL, err := url.Parse(uploaded.Polaris.ContentURL)
	if err != nil {
		t.Fatalf("parse content URL: %v", err)
	}
	request = httptest.NewRequest(http.MethodGet, contentURL.RequestURI(), nil)
	request.Header.Set("Authorization", "Bearer secret")
	response = httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "file_integrity_failed") {
		t.Fatalf("damaged object = %d %s", response.Code, response.Body)
	}
}

func TestFilesUploadPopularDocumentAndImageTypes(t *testing.T) {
	cfg := testConfig(t)
	defaultCfg := config.Default()
	cfg.Files = defaultCfg.Files
	cfg.Files.Enabled = true
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "50/min",
		AllowedModels: []string{"*"},
	}}
	engine := newGateway(t, Dependencies{Config: cfg})

	cases := []struct {
		name     string
		filename string
		mimeType string
		data     []byte
	}{
		{name: "pdf", filename: "report.pdf", mimeType: "application/pdf", data: []byte("%PDF-1.4\n%%EOF\n")},
		{name: "docx", filename: "report.docx", mimeType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document", data: minimalZipPackage(t, map[string]string{
			"[Content_Types].xml": `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"></Types>`,
			"word/document.xml":   `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>Hello DOCX</w:t></w:r></w:p></w:body></w:document>`,
		})},
		{name: "xlsx", filename: "sheet.xlsx", mimeType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", data: minimalZipPackage(t, map[string]string{
			"[Content_Types].xml": `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"></Types>`,
			"xl/workbook.xml":     `<?xml version="1.0"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"></workbook>`,
		})},
		{name: "pptx", filename: "deck.pptx", mimeType: "application/vnd.openxmlformats-officedocument.presentationml.presentation", data: minimalZipPackage(t, map[string]string{
			"[Content_Types].xml":  `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"></Types>`,
			"ppt/presentation.xml": `<?xml version="1.0"?><p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"></p:presentation>`,
		})},
		{name: "markdown", filename: "note.md", mimeType: "text/markdown", data: []byte("# Title\n\nbody\n")},
		{name: "csv", filename: "data.csv", mimeType: "text/csv", data: []byte("name,value\npolaris,1\n")},
		{name: "png", filename: "pixel.png", mimeType: "image/png", data: tinyPNGBytes(t)},
		{name: "jpeg", filename: "pixel.jpg", mimeType: "image/jpeg", data: []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x01, 0x00, 0x48, 0x00, 0x48, 0x00, 0x00, 0xff, 0xd9}},
		{name: "gif", filename: "pixel.gif", mimeType: "image/gif", data: []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")},
		{name: "webp", filename: "pixel.webp", mimeType: "image/webp", data: minimalWebPVP8XBytes(2, 3)},
		{name: "svg", filename: "icon.svg", mimeType: "image/svg+xml", data: []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="20"></svg>`)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, contentType := multipartFileBody(t, "file", tc.filename, tc.mimeType, tc.data)
			req := httptest.NewRequest(http.MethodPost, "/v1/files", body)
			req.Header.Set("Authorization", "Bearer secret")
			req.Header.Set("Content-Type", contentType)
			res := httptest.NewRecorder()
			engine.ServeHTTP(res, req)
			if res.Code != http.StatusOK {
				t.Fatalf("expected upload 200 for %s, got %d body=%s", tc.mimeType, res.Code, res.Body.String())
			}
			var uploaded struct {
				ID      string `json:"id"`
				Polaris struct {
					MimeType string `json:"mime_type"`
				} `json:"polaris"`
			}
			if err := json.Unmarshal(res.Body.Bytes(), &uploaded); err != nil {
				t.Fatalf("decode upload response: %v", err)
			}
			if !strings.HasPrefix(uploaded.ID, "pl_file_") || uploaded.Polaris.MimeType != tc.mimeType {
				t.Fatalf("unexpected upload response %#v", uploaded)
			}
		})
	}
}

func TestFilesUploadHardFileBudgetRejectsOverage(t *testing.T) {
	cfg := testConfig(t)
	defaultCfg := config.Default()
	cfg.Files = defaultCfg.Files
	cfg.Files.Enabled = true
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "20/min",
		AllowedModels: []string{"*"},
	}}

	sqliteStore := testSQLiteStore(t)
	if err := sqliteStore.CreateProject(t.Context(), store.Project{ID: "legacy-default", Name: "legacy-default", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("CreateProject() error = %v", err)
	}
	if err := sqliteStore.CreateBudget(t.Context(), store.Budget{
		ID:             "bud_files",
		ProjectID:      "legacy-default",
		Name:           "file limit",
		Mode:           store.BudgetModeHard,
		LimitFileBytes: 4,
		Window:         "monthly",
		CreatedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateBudget() error = %v", err)
	}
	engine := newGateway(t, Dependencies{
		Config:      cfg,
		Persistence: NewEvaluationPersistence(sqliteStore),
	})

	body, contentType := multipartFileBody(t, "file", "note.txt", "text/plain", []byte("hello"))
	req := httptest.NewRequest(http.MethodPost, "/v1/files", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", contentType)
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusTooManyRequests {
		t.Fatalf("expected upload 429, got %d body=%s", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), `"type":"budget_exceeded"`) || !strings.Contains(res.Body.String(), `"code":"budget_exceeded"`) {
		t.Fatalf("expected budget_exceeded response, got %s", res.Body.String())
	}
}

func TestChatWithPolarisFileTriggersOpenAIMaterialization(t *testing.T) {
	var mu sync.Mutex
	uploadCalls := 0
	chatCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/files":
			mu.Lock()
			uploadCalls++
			mu.Unlock()
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Fatalf("ParseMultipartForm() error = %v", err)
			}
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Fatalf("FormFile(file) error = %v", err)
			}
			defer func() {
				_ = file.Close()
			}()
			data, err := io.ReadAll(file)
			if err != nil {
				t.Fatalf("ReadAll(file) error = %v", err)
			}
			if !bytes.HasPrefix(data, []byte("%PDF")) {
				t.Fatalf("expected PDF bytes, got %q", string(data))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"file_openai_lazy","object":"file","bytes":18,"filename":"report.pdf","purpose":"user_data","created_at":1714857600}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
			mu.Lock()
			chatCalls++
			mu.Unlock()
			var payload struct {
				Model    string `json:"model"`
				Messages []struct {
					Content []struct {
						Type string `json:"type"`
						File struct {
							FileID string `json:"file_id"`
						} `json:"file"`
					} `json:"content"`
				} `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode chat payload: %v", err)
			}
			if payload.Model != "gpt-6.2-sol" {
				t.Fatalf("expected provider model gpt-6.2-sol, got %q", payload.Model)
			}
			if len(payload.Messages) != 1 || len(payload.Messages[0].Content) != 2 {
				t.Fatalf("unexpected chat payload %#v", payload)
			}
			filePart := payload.Messages[0].Content[1]
			if filePart.Type != "file" || filePart.File.FileID != "file_openai_lazy" {
				t.Fatalf("expected resolved provider file id, got %#v", filePart)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":"chatcmpl_file",
				"object":"chat.completion",
				"created":1714857601,
				"model":"gpt-6.2-sol",
				"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
				"usage":{"prompt_tokens":12,"completion_tokens":2,"total_tokens":14}
			}`))
		default:
			t.Fatalf("unexpected upstream request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer upstream.Close()

	cfg := testConfigWithOpenAIBaseURL(t, upstream.URL+"/v1")
	defaultCfg := config.Default()
	cfg.Files = defaultCfg.Files
	cfg.Files.Enabled = true
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "20/min",
		AllowedModels: []string{"*"},
	}}
	model := cfg.Providers["openai"].Models["gpt-6.2-sol"]
	model.Capabilities = append(model.Capabilities, modality.CapabilityPDFInput, modality.CapabilityFileReference)
	cfg.Providers["openai"].Models["gpt-6.2-sol"] = model
	engine := newGateway(t, Dependencies{Config: cfg})

	body, contentType := multipartFileBody(t, "file", "report.pdf", "application/pdf", []byte("%PDF-1.4\nfile bytes"))
	req := httptest.NewRequest(http.MethodPost, "/v1/files", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", contentType)
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected upload 200, got %d body=%s", res.Code, res.Body.String())
	}
	var uploaded struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &uploaded); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{
		"model":"openai/gpt-6.2-sol",
		"messages":[{
			"role":"user",
			"content":[
				{"type":"text","text":"summarize"},
				{"type":"file","file":{"file_id":%q,"mime_type":"application/pdf","filename":"report.pdf"}}
			]
		}]
	}`, uploaded.ID)))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected chat 200, got %d body=%s", res.Code, res.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if uploadCalls != 1 || chatCalls != 1 {
		t.Fatalf("expected one materialization and one chat, got upload=%d chat=%d", uploadCalls, chatCalls)
	}
}

func TestChatWithPolarisImageUsesOpenAIVisionPayload(t *testing.T) {
	chatCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/files" {
			t.Fatalf("image chat should not materialize through OpenAI Files API")
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("unexpected upstream request %s %s", r.Method, r.URL.Path)
		}
		chatCalls++
		var payload struct {
			Messages []struct {
				Content []struct {
					Type     string `json:"type"`
					ImageURL struct {
						URL string `json:"url"`
					} `json:"image_url"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode chat payload: %v", err)
		}
		if len(payload.Messages) != 1 || len(payload.Messages[0].Content) != 2 {
			t.Fatalf("unexpected chat payload %#v", payload)
		}
		imagePart := payload.Messages[0].Content[1]
		if imagePart.Type != "image_url" || !strings.HasPrefix(imagePart.ImageURL.URL, "data:image/png;base64,") {
			t.Fatalf("expected image_url data URI, got %#v", imagePart)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl_image",
			"object":"chat.completion",
			"created":1714857601,
			"model":"gpt-6.2-sol",
			"choices":[{"index":0,"message":{"role":"assistant","content":"seen"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":20,"completion_tokens":2,"total_tokens":22}
		}`))
	}))
	defer upstream.Close()

	cfg := testConfigWithOpenAIBaseURL(t, upstream.URL+"/v1")
	defaultCfg := config.Default()
	cfg.Files = defaultCfg.Files
	cfg.Files.Enabled = true
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "20/min",
		AllowedModels: []string{"*"},
	}}
	engine := newGateway(t, Dependencies{Config: cfg})

	pngBytes := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	body, contentType := multipartFileBody(t, "file", "pixel.png", "image/png", pngBytes)
	req := httptest.NewRequest(http.MethodPost, "/v1/files", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", contentType)
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected upload 200, got %d body=%s", res.Code, res.Body.String())
	}
	var uploaded struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &uploaded); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{
		"model":"openai/gpt-6.2-sol",
		"messages":[{
			"role":"user",
			"content":[
				{"type":"text","text":"what is in this image?"},
				{"type":"file","file":{"file_id":%q,"mime_type":"image/png","filename":"pixel.png"}}
			]
		}]
	}`, uploaded.ID)))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected chat 200, got %d body=%s", res.Code, res.Body.String())
	}
	if chatCalls != 1 {
		t.Fatalf("expected one chat call, got %d", chatCalls)
	}
}

func TestFilesTenantIsolationReturnsNotFound(t *testing.T) {
	cfg := testConfig(t)
	defaultCfg := config.Default()
	cfg.Files = defaultCfg.Files
	cfg.Files.Enabled = true
	cfg.Auth.Mode = config.AuthModeVirtualKeys
	cfg.Auth.BootstrapAdminKeyHash = middleware.HashAPIKey("admin")
	cfg.Cache.RateLimit.Default = "50/min"

	sqliteStore := testSQLiteStore(t)
	for _, projectID := range []string{"proj_a", "proj_b"} {
		if err := sqliteStore.CreateProject(t.Context(), store.Project{ID: projectID, Name: projectID, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatalf("CreateProject(%s) error = %v", projectID, err)
		}
	}
	keys := []struct {
		id        string
		projectID string
		raw       string
	}{
		{id: "vk_a", projectID: "proj_a", raw: "secret-a"},
		{id: "vk_b", projectID: "proj_b", raw: "secret-b"},
	}
	for _, key := range keys {
		if err := sqliteStore.CreateVirtualKey(t.Context(), store.VirtualKey{
			ID:            key.id,
			ProjectID:     key.projectID,
			Name:          key.id,
			KeyHash:       middleware.HashAPIKey(key.raw),
			KeyPrefix:     key.raw[:8],
			AllowedModels: []string{"*"},
			CreatedAt:     time.Now().UTC(),
		}); err != nil {
			t.Fatalf("CreateVirtualKey(%s) error = %v", key.id, err)
		}
	}
	engine := newGateway(t, Dependencies{
		Config:      cfg,
		Persistence: NewEvaluationPersistence(sqliteStore),
	})

	body, contentType := multipartFileBody(t, "file", "note.txt", "text/plain", []byte("project A"))
	req := httptest.NewRequest(http.MethodPost, "/v1/files", body)
	req.Header.Set("Authorization", "Bearer secret-a")
	req.Header.Set("Content-Type", contentType)
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected upload 200, got %d body=%s", res.Code, res.Body.String())
	}
	var uploaded struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &uploaded); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/files/"+uploaded.ID, nil)
	req.Header.Set("Authorization", "Bearer secret-b")
	res = httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusNotFound {
		t.Fatalf("expected cross-project 404, got %d body=%s", res.Code, res.Body.String())
	}
}
