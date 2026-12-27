package uploads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/blob"
	"github.com/gin-gonic/gin"
)

const maxNameLength = 255

// recordTime limits what still has to be recorded after the caller has gone.
const recordTime = 10 * time.Second

// Upload handles POST /v1/files.
func (h *Handler) Upload(c *gin.Context) error {
	who, err := h.identify(c)
	if err != nil {
		return err
	}
	key, err := idempotencyKey(c, who)
	if err != nil {
		return err
	}
	cfg := who.snapshot.Config
	blobs, err := files.ActiveBlobStore(cfg.Files)
	if err != nil {
		return files.StorageOutage(err)
	}
	limits := limits{
		total:  config.EffectiveMaxFileUploadBytes(cfg.Files.Ingestion.MaxUploadBytes),
		inline: cfg.Files.Storage.InlineMaxBytes,
	}
	if blobs == nil {
		limits.total = min(limits.total, limits.inline)
	}
	received, err := receive(c, cfg, limits)
	if err != nil {
		return err
	}
	defer func() { received.content.Close() }()
	file, err := newFile(who, received, time.Now().UTC())
	if err != nil {
		return err
	}

	evaluating := !projectMode(who.AuthContext)
	if evaluating {
		if err := h.ensureProject(c.Request.Context(), who.project); err != nil {
			return err
		}
	}
	earlier, err := h.once(c.Request.Context(), key, cfg.Reliability.Idempotency.TTL, file, received.hash(), func(ctx context.Context) error {
		if received.content == nil {
			if err := h.fetch(ctx, cfg, received, limits); err != nil {
				return err
			}
		}
		if err := addContent(file, received, config.EffectiveAllowedMime(cfg.Files.Ingestion.AllowedMime)); err != nil {
			return err
		}
		if evaluating {
			if err := h.checkBudgets(ctx, c, who, file); err != nil {
				return err
			}
		}
		return h.persist(ctx, cfg, blobs, file, received.content)
	})
	if err != nil {
		return err
	}
	if earlier != nil {
		c.Header("Idempotency-Replayed", "true")
		file = earlier
	} else {
		h.audit(c, "file.upload", file, nil)
	}
	middleware.SetRequestOutcome(c, middleware.RequestOutcome{Modality: modality.ModalityFiles, StatusCode: http.StatusOK})
	return respond(c, who, file)
}

// newFile returns the record of an upload, without what its content says.
func newFile(who *caller, from *source, now time.Time) (*store.File, error) {
	name, err := fileName(from.name)
	if err != nil {
		return nil, err
	}
	purpose := modality.FilePurposeUserData
	if from.purpose != "" {
		if purpose, err = parsePurpose(from.purpose); err != nil {
			return nil, err
		}
	}
	cfg := who.snapshot.Config
	expiresAt, err := expiry(from.expiresAt, cfg.Files.Lifecycle, cfg.Deployment.Profile == config.DeploymentProduction, now)
	if err != nil {
		return nil, err
	}
	id := uuid.NewV7() // lists are in the order of the IDs, the newest file first
	return &store.File{
		PolarisID: files.IDPrefix + hex.EncodeToString(id[:]), OrganizationID: who.OrganizationID, ProjectID: who.project, KeyID: who.KeyID,
		OriginalFilename: name, Purpose: purpose, Metadata: from.metadata,
		CreatedAt: now, ExpiresAt: expiresAt,
		AdmissionLimitBytes:       cfg.Files.Storage.MaxProjectBytes,
		AdmissionLimitCount:       cfg.Files.Storage.MaxProjectFiles,
		AdmissionLimitStagedBytes: cfg.Files.Storage.MaxStagedBytes,
	}, nil
}

func addContent(file *store.File, from *source, allowed []string) error {
	kind, err := mediaType(from, allowed)
	if err != nil {
		return err
	}
	file.Sha256, file.Size, file.MimeType = from.content.sha256, from.content.size, kind
	return nil
}

// fileName returns the last element of a path in the style of any system.
func fileName(name string) (string, error) {
	name = path.Base(strings.ReplaceAll(strings.TrimSpace(name), `\`, "/"))
	if name == "." || name == ".." || name == "/" {
		return "file", nil
	}
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameLength || strings.ContainsFunc(name, unicode.IsControl) {
		return "", apierror.InvalidRequest("invalid_filename", "filename", "A filename can have up to 255 characters and no control characters.")
	}
	return name, nil
}

// expiry returns when a file ends that the caller wants to keep until the requested
// time, or nil if it stays.
func expiry(requested string, lifecycle config.FileLifecycleConfig, production bool, now time.Time) (*time.Time, error) {
	if requested == "" {
		if lifecycle.DefaultTTL > 0 {
			expires := now.Add(lifecycle.DefaultTTL)
			return &expires, nil
		}
		if production {
			return nil, unavailable("file_retention_unconfigured", "Production file retention is not configured.")
		}
		return nil, nil
	}
	expires, err := time.Parse(time.RFC3339, requested)
	if err != nil {
		return nil, apierror.InvalidRequest("invalid_expires_at", "expires_at", "Field 'expires_at' must be RFC3339.")
	}
	switch {
	case !expires.After(now):
		return nil, apierror.InvalidRequest("invalid_expires_at", "expires_at", "File expiry must be in the future.")
	case lifecycle.MaxTTL > 0 && expires.After(now.Add(lifecycle.MaxTTL)):
		return nil, apierror.InvalidRequest("file_expiry_too_long", "expires_at", "File expiry exceeds the operator maximum retention.")
	}
	return &expires, nil
}

// persist stores a file with its content. A large one goes to the object store. The
// record of it comes first, so that an object that nobody finishes is deleted.
func (h *Handler) persist(ctx context.Context, cfg *config.Config, blobs blob.BlobStore, file *store.File, content *content) error {
	if content.file == nil {
		file.InlineBytes, file.HasInlineBytes = content.inline, true
		return admissionError(ctx, h.deps.Store.CreateFile(ctx, *file))
	}
	namespaces, err := files.BlobStoreNamespaces(cfg)
	if err != nil {
		return files.StorageOutage(err)
	}
	file.BlobKey, file.BlobNamespace = blobKey(file), namespaces[0]
	if err := h.deps.Store.BeginFileBlobUpload(ctx, *file, time.Now().UTC().Add(cfg.Files.Lifecycle.UploadGracePeriod)); err != nil {
		return admissionError(ctx, err)
	}
	if err = blobs.Put(ctx, file.BlobKey, content.reader(), content.size, file.MimeType); err != nil {
		err = files.StorageOutage(err)
	} else {
		err = h.deps.Store.CommitFileBlobUpload(ctx, file.PolarisID, time.Now().UTC())
	}
	if err != nil {
		// If this fails, the upload ends with its grace period.
		_ = h.deps.Store.AbortFileBlobUpload(ctx, file.PolarisID, time.Now().UTC())
		return endpoint.StoreError(ctx, err)
	}
	return nil
}

// blobKey names the object of a file. It does not reveal the project.
func blobKey(file *store.File) string {
	project := sha256.Sum256([]byte(file.ProjectID))
	return "projects/" + hex.EncodeToString(project[:16]) + "/files/" + file.PolarisID + "/sha256/" + file.Sha256[:2] + "/" + file.Sha256
}

// admissionError explains why a project gets no room for a file.
func admissionError(ctx context.Context, err error) error {
	var refusal *apierror.APIError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrFileQuotaExceeded):
		refusal = apierror.NewError(http.StatusTooManyRequests, "budget_exceeded", "file_quota_exceeded", "file", "Project file storage quota has been exceeded.")
	case errors.Is(err, store.ErrFileStagingLimitExceeded):
		refusal = apierror.NewError(http.StatusTooManyRequests, "budget_exceeded", "file_staging_capacity_exceeded", "file", "Project has too many bytes in concurrent or recovery-pending file uploads.")
	default:
		return endpoint.StoreError(ctx, err)
	}
	if admission, ok := errors.AsType[*store.FileAdmissionError](err); ok {
		_ = refusal.WithDetails(map[string]any{
			"current_file_bytes": admission.CurrentBytes, "next_file_bytes": admission.NextBytes, "limit_file_bytes": admission.LimitBytes,
			"current_file_count": admission.CurrentCount, "next_file_count": admission.NextCount, "limit_file_count": admission.LimitCount,
		})
	}
	return refusal
}
