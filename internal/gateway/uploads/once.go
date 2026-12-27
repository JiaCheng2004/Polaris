package uploads

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

const (
	keyHeader   = "Idempotency-Key"
	maxKeyBytes = 255
	// claimLease is how long an upload that broke off blocks its key.
	claimLease       = 15 * time.Minute
	defaultRetention = 24 * time.Hour
)

// idempotencyKey returns the key of an upload, or "" if it has none. It is known
// before the file, so nobody uploads one in vain.
func idempotencyKey(c *gin.Context, who *caller) (string, error) {
	key := strings.TrimSpace(c.GetHeader(keyHeader))
	switch {
	case key == "" && projectMode(who.AuthContext) && who.snapshot.Config.Reliability.Idempotency.Enabled:
		return "", apierror.InvalidRequest("idempotency_key_required", keyHeader, "File uploads require an Idempotency-Key header.")
	case len(key) > maxKeyBytes:
		return "", apierror.InvalidRequest("invalid_idempotency_key", keyHeader, "Idempotency-Key must not exceed 255 bytes.")
	case !utf8.ValidString(key): // which PostgreSQL cannot store
		return "", apierror.InvalidRequest("invalid_idempotency_key", keyHeader, "Idempotency-Key must be text in UTF-8.")
	}
	return key, nil
}

// once completes and stores a file with persist, unless an earlier request with the
// same key has done so. Then it returns the file of that request. The hash tells other
// uploads from this one.
func (h *Handler) once(ctx context.Context, key string, retention time.Duration, file *store.File, hash string, persist func(ctx context.Context) error) (*store.File, error) {
	if key == "" {
		return nil, persist(ctx)
	}
	now := time.Now().UTC()
	retention = cmp.Or(retention, defaultRetention)
	lease := min(claimLease, retention/2)
	claim, err := h.deps.Store.ClaimFileUpload(ctx, store.FileUploadClaim{
		ProjectID: file.ProjectID, Key: key, InputHash: hash, PolarisID: file.PolarisID,
		LeaseExpiresAt: now.Add(lease), ExpiresAt: now.Add(retention),
	}, now)
	if err != nil {
		return nil, endpoint.StoreError(ctx, err)
	}
	switch claim.Outcome {
	case store.FileUploadClaimConflict:
		return nil, apierror.NewError(http.StatusConflict, "conflict_error", "idempotency_key_reuse", keyHeader, "This Idempotency-Key was already used with different file content or metadata.")
	case store.FileUploadClaimInProgress:
		busy := apierror.NewError(http.StatusConflict, "conflict_error", "idempotency_in_progress", keyHeader, "A file upload with this Idempotency-Key is still in progress.")
		busy.RetryAfter = time.Second
		return nil, busy
	case store.FileUploadClaimReplay:
		earlier, err := h.deps.Store.GetFileMetadataForProject(ctx, claim.PolarisID, file.ProjectID)
		if err != nil {
			return nil, endpoint.StoreError(ctx, err)
		}
		return earlier, nil
	}

	// An upload that broke off is continued under its ID.
	file.PolarisID = claim.PolarisID
	working, stop := files.KeepLease(ctx, lease/3, store.ErrNotFound, func(ctx context.Context) error {
		ctx, done := context.WithTimeout(ctx, recordTime)
		defer done()
		return h.deps.Store.RenewFileUpload(ctx, file.ProjectID, key, hash, file.PolarisID, claim.LeaseToken, time.Now().UTC().Add(lease))
	})
	err = persist(working)
	lost := errors.Is(context.Cause(working), store.ErrNotFound)
	stop()

	// The key must say what became of the upload, also if the caller has gone.
	recording, done := context.WithTimeout(context.WithoutCancel(ctx), recordTime)
	defer done()
	if err != nil {
		if lost {
			err = apierror.NewError(http.StatusServiceUnavailable, "internal_error", "file_idempotency_lease_lost", keyHeader, "The upload took too long; retry with the same Idempotency-Key.")
		}
		_ = h.deps.Store.ReleaseFileUpload(recording, file.ProjectID, key, hash, file.PolarisID, claim.LeaseToken) // or the lease ends
		return nil, err
	}
	if err := h.deps.Store.CompleteFileUpload(recording, file.ProjectID, key, hash, file.PolarisID, claim.LeaseToken, time.Now().UTC()); err != nil {
		// The file is there, and the key leads to it.
		slog.WarnContext(ctx, "the claim of a file upload stays open until its lease ends", "file_id", file.PolarisID, "error", err)
	}
	return nil, nil
}
