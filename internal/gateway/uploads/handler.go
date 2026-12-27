// Package uploads serves the files API. A project uploads a file once and refers to it
// by ID in its requests, for which package files brings it to the providers.
//
//	upload.go     from the request to a stored file
//	source.go     what a caller sends: a form with the file, or a URL
//	staging.go    the content before it is stored
//	mediatype.go  what kind of file it is
//	once.go       uploads with an Idempotency-Key
//	evaluation.go projects and file budgets of the evaluation modes
//	content.go    downloads through signed links
package uploads

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway/capability"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

const maxPage = 100

// Deps is what a Handler needs from the process.
type Deps struct {
	Runtime    *gwruntime.Holder
	Store      Store
	Evaluation Evaluation              // nil with project authentication
	Audit      *store.AsyncAuditLogger // nil if auditing is off
}

// Store keeps the files of projects.
type Store interface {
	files.ContentStore
	CreateFile(ctx context.Context, file store.File) error
	BeginFileBlobUpload(ctx context.Context, file store.File, cleanupAfter time.Time) error
	CommitFileBlobUpload(ctx context.Context, polarisID string, committedAt time.Time) error
	AbortFileBlobUpload(ctx context.Context, polarisID string, abortedAt time.Time) error
	ClaimFileUpload(ctx context.Context, claim store.FileUploadClaim, now time.Time) (store.FileUploadClaimResult, error)
	RenewFileUpload(ctx context.Context, projectID, key, inputHash, polarisID string, leaseToken int64, leaseExpiresAt time.Time) error
	CompleteFileUpload(ctx context.Context, projectID, key, inputHash, polarisID string, leaseToken int64, completedAt time.Time) error
	ReleaseFileUpload(ctx context.Context, projectID, key, inputHash, polarisID string, leaseToken int64) error
	GetFileMetadataForProject(ctx context.Context, polarisID, projectID string) (*store.File, error)
	ListFiles(ctx context.Context, filter store.FileFilter) ([]store.File, error)
	TombstoneFile(ctx context.Context, polarisID string, deletedAt time.Time) error
}

// Handler serves the endpoints for files.
type Handler struct {
	deps      Deps
	downloads func(cfg *config.Config) downloader
}

// New returns a Handler.
func New(deps Deps) *Handler { return &Handler{deps: deps, downloads: safeDownloads} }

// caller is who sends a request, and the configuration that applies to it.
type caller struct {
	middleware.AuthContext
	snapshot *gwruntime.Snapshot
	project  string // owns the files
}

func (h *Handler) identify(c *gin.Context) (*caller, error) {
	snapshot := middleware.RuntimeSnapshot(c, h.deps.Runtime)
	if snapshot == nil {
		return nil, unavailable("runtime_unavailable", "Runtime configuration is unavailable.")
	}
	if !snapshot.Config.Files.Enabled {
		return nil, apierror.NewError(http.StatusNotFound, "invalid_request_error", "files_disabled", "", "Files API is disabled.")
	}
	if capability.Ready(snapshot.Config.Security.TokenSigning) != nil {
		return nil, unavailable("token_signing_unavailable", "File download token signing is unavailable.")
	}
	auth := middleware.GetAuthContext(c)
	if !auth.AllowsModality(modality.ModalityFiles) {
		return nil, apierror.NewError(http.StatusForbidden, "permission_error", "modality_not_allowed", "", "API key is not permitted to use files.")
	}
	if projectMode(auth) && (strings.TrimSpace(auth.ProjectID) == "" || strings.TrimSpace(auth.OrganizationID) == "") {
		return nil, unavailable("project_identity_unavailable", "Authenticated project identity is unavailable.")
	}
	return &caller{AuthContext: auth, snapshot: snapshot, project: auth.FileProject()}, nil
}

func projectMode(auth middleware.AuthContext) bool {
	return auth.Mode == string(config.AuthModeProject)
}

func unavailable(code, message string) error {
	return apierror.NewError(http.StatusServiceUnavailable, "internal_error", code, "", message)
}

// credential names what the caller signs in with.
func (who *caller) credential() string {
	return cmp.Or(strings.TrimSpace(who.KeyID), strings.TrimSpace(who.PrincipalID), strings.TrimSpace(who.OwnerID), "anonymous")
}

// List handles GET /v1/files.
func (h *Handler) List(c *gin.Context) error {
	who, err := h.identify(c)
	if err != nil {
		return err
	}
	limit, err := endpoint.QueryLimit(c, maxPage, maxPage)
	if err != nil {
		return err
	}
	after := strings.TrimSpace(c.Query("after"))
	if after != "" && !validID(after) {
		return apierror.InvalidRequest("invalid_after", "after", "Field 'after' must be the ID of a file.")
	}
	var purpose modality.FilePurpose // any
	if raw := strings.TrimSpace(c.Query("purpose")); raw != "" {
		if purpose, err = parsePurpose(raw); err != nil {
			return err
		}
	}
	found, err := h.deps.Store.ListFiles(c.Request.Context(), store.FileFilter{
		ProjectID: who.project, Purpose: purpose, AfterID: after, Limit: limit + 1,
	})
	if err != nil {
		return endpoint.StoreError(c.Request.Context(), err)
	}
	page := struct {
		Object  string     `json:"object"`
		Data    []document `json:"data"`
		HasMore bool       `json:"has_more"`
	}{Object: "list", Data: []document{}, HasMore: len(found) > limit}
	for _, file := range found[:min(len(found), limit)] {
		described, err := describe(who, &file)
		if err != nil {
			return err
		}
		page.Data = append(page.Data, described)
	}
	c.JSON(http.StatusOK, page)
	return nil
}

// Get handles GET /v1/files/:id.
func (h *Handler) Get(c *gin.Context) error {
	who, err := h.identify(c)
	if err != nil {
		return err
	}
	file, err := h.find(c, who)
	if err != nil {
		return err
	}
	return respond(c, who, file)
}

// Delete handles DELETE /v1/files/:id. Afterwards nobody can use the file. Its copies
// in the object store and at providers are deleted in the background.
func (h *Handler) Delete(c *gin.Context) error {
	who, err := h.identify(c)
	if err != nil {
		return err
	}
	file, err := h.find(c, who)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := h.deps.Store.TombstoneFile(ctx, file.PolarisID, time.Now().UTC()); errors.Is(err, store.ErrNotFound) {
		return notFound("id")
	} else if err != nil {
		return endpoint.StoreError(ctx, err)
	}
	h.audit(c, "file.delete", file, nil)
	c.Status(http.StatusNoContent)
	return nil
}

// find returns what is known about the file that the path names.
func (h *Handler) find(c *gin.Context, who *caller) (*store.File, error) {
	id := c.Param("id")
	if !validID(id) {
		return nil, notFound("id")
	}
	file, err := h.deps.Store.GetFileMetadataForProject(c.Request.Context(), id, who.project)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("id")
	}
	if err != nil {
		return nil, endpoint.StoreError(c.Request.Context(), err)
	}
	if file.ExpiresAt != nil && !time.Now().Before(*file.ExpiresAt) {
		return nil, gone("id", "File has expired.")
	}
	return file, nil
}

func validID(id string) bool {
	const characters = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	random, ok := strings.CutPrefix(id, files.IDPrefix)
	return ok && random != "" && strings.Trim(random, characters) == ""
}

func notFound(param string) error {
	return apierror.NewError(http.StatusNotFound, "invalid_request_error", "file_not_found", param, "File was not found.")
}

func gone(param, message string) error {
	return apierror.NewError(http.StatusGone, "invalid_request_error", "file_expired", param, message)
}

func parsePurpose(raw string) (modality.FilePurpose, error) {
	purpose := modality.FilePurpose(raw)
	if !purpose.Valid() {
		return "", apierror.InvalidRequest("invalid_purpose", "purpose", "File purpose is invalid.")
	}
	return purpose, nil
}

// document is how callers see a file.
type document struct {
	ID        string               `json:"id"`
	Object    string               `json:"object"`
	Bytes     int64                `json:"bytes"`
	CreatedAt int64                `json:"created_at"`
	Filename  string               `json:"filename"`
	Purpose   modality.FilePurpose `json:"purpose"`
	Polaris   details              `json:"polaris"`
}

type details struct {
	SHA256         string            `json:"sha256"`
	MimeType       string            `json:"mime_type"`
	ProjectID      string            `json:"project_id"`
	ExpiresAt      *int64            `json:"expires_at"`
	HasInlineBytes bool              `json:"has_inline_bytes"`
	HasBlobBacking bool              `json:"has_blob_backing"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	ContentURL     string            `json:"content_url"`
}

func describe(who *caller, file *store.File) (document, error) {
	token, err := signLink(who, file)
	if err != nil {
		return document{}, err
	}
	described := document{
		ID: file.PolarisID, Object: "file", Bytes: file.Size, CreatedAt: file.CreatedAt.Unix(),
		Filename: file.OriginalFilename, Purpose: file.Purpose,
		Polaris: details{
			SHA256: file.Sha256, MimeType: file.MimeType, ProjectID: file.ProjectID, Metadata: file.Metadata,
			HasInlineBytes: file.HasInlineBytes, HasBlobBacking: file.BlobKey != "",
			ContentURL: "/v1/files/" + file.PolarisID + "/content?token=" + url.QueryEscape(token),
		},
	}
	if file.ExpiresAt != nil {
		expires := file.ExpiresAt.Unix()
		described.Polaris.ExpiresAt = &expires
	}
	return described, nil
}

func respond(c *gin.Context, who *caller, file *store.File) error {
	described, err := describe(who, file)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, described)
	return nil
}

func (h *Handler) audit(c *gin.Context, kind string, file *store.File, more map[string]any) {
	metadata := map[string]any{"polaris_id": file.PolarisID, "size": file.Size, "mime_type": file.MimeType}
	maps.Copy(metadata, more)
	event := middleware.AuditEvent(c, kind, "file", file.PolarisID, metadata)
	event.ProjectID = file.ProjectID
	h.deps.Audit.Keep(c.Request.Context(), event)
}
