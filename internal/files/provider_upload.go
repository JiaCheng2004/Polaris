package files

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

const (
	// uploadLease is how long a crashed upload blocks the next one.
	uploadLease        = 2 * time.Minute
	uploadLeaseRenewal = uploadLease / 4
	uploadPollMin      = 50 * time.Millisecond
	uploadPollMax      = time.Second
	uploadSaveLimit    = 5 * time.Second
	uploadUndoLimit    = 10 * time.Second
)

// providerUpload gives a provider its copy of a file. A claim in the database
// lets one request at a time do this, across all servers.
type providerUpload struct {
	Resolver
	adapter    modality.FilesAdapter
	file       *store.File
	namespaces []string
	claim      store.FileProviderMaterializationClaim
}

// run returns the provider file, which this request or another one uploads.
func (u providerUpload) run(ctx context.Context) (*store.FileProviderHandle, error) {
	// Requests in this process wait here, so that only one of them polls the
	// database.
	release, err := materializeLocks.acquire(ctx, u.claim.PolarisID+"\x00"+u.claim.Namespace)
	if err != nil {
		return nil, err
	}
	defer release()

	u.claim.ClaimID = "fmc_" + uuid.New().String()
	handle, err := u.waitForTurn(ctx)
	if err != nil || handle != nil {
		return handle, err
	}
	uploaded, err := u.send(ctx)
	if uploaded == nil {
		u.releaseClaim(ctx)
		return nil, err
	}
	handle = u.handleFor(uploaded)
	if err != nil {
		u.discard(ctx, handle)
		return nil, err
	}
	return u.commit(ctx, handle)
}

// currentHandle returns the provider file that this request can use, or nil.
func (u providerUpload) currentHandle(ctx context.Context) (*store.FileProviderHandle, error) {
	handles, err := u.Store.ListFileProviderHandles(ctx, u.file.PolarisID)
	if err != nil {
		return nil, fileStoreError(err)
	}
	now := time.Now()
	best := len(u.namespaces)
	var current *store.FileProviderHandle
	for _, handle := range handles {
		if rank := slices.Index(u.namespaces, handle.Namespace); rank >= 0 && rank < best && handle.Live(now) {
			best, current = rank, &handle
		}
	}
	return current, nil
}

// waitForTurn returns the provider file as soon as there is one. It returns nil
// when this request holds the claim and has to upload the file.
func (u providerUpload) waitForTurn(ctx context.Context) (*store.FileProviderHandle, error) {
	for pause := uploadPollMin; ; pause = min(2*pause, uploadPollMax) {
		if handle, err := u.currentHandle(ctx); err != nil || handle != nil {
			return handle, err
		}
		now := time.Now().UTC()
		claim := u.claim
		claim.CreatedAt, claim.LeaseExpiresAt = now, now.Add(uploadLease)
		err := u.Store.ClaimFileProviderMaterialization(ctx, claim, now)
		if !errors.Is(err, store.ErrFileMaterializationInProgress) {
			return nil, fileStoreError(err)
		}
		if err := sleep(ctx, pause); err != nil {
			return nil, err
		}
	}
}

// send uploads the file. If it returns a provider file together with an error,
// nobody can use that file and it has to be deleted.
func (u providerUpload) send(ctx context.Context) (*modality.ProviderFileHandle, error) {
	content, err := Open(ctx, u.Store, u.Config, u.file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = content.Close() }()
	if u.BeforeMaterialize != nil {
		if err := u.BeforeMaterialize(); err != nil {
			return nil, err
		}
	}
	ctx, stop := u.keepClaim(ctx)
	defer stop()
	uploaded, err := u.adapter.Materialize(ctx, &modality.FileMaterializeRequest{
		MimeType: u.file.MimeType,
		Filename: u.file.OriginalFilename,
		Purpose:  u.file.Purpose,
		Body:     content,
		Size:     u.file.Size,
		MaxBytes: config.EffectiveMaxFileUploadBytes(u.Config.Ingestion.MaxUploadBytes),
	})
	if uploaded != nil && strings.TrimSpace(uploaded.ProviderFileID) == "" {
		uploaded = nil
	}
	switch {
	case content.err != nil:
		return uploaded, content.err
	case err != nil:
		return uploaded, uploadError(err)
	case uploaded == nil:
		return nil, apierror.NewError(http.StatusBadGateway, "provider_error", "provider_invalid_response", "file_id", "Provider file materialization returned no file id.")
	case !content.verified:
		return uploaded, uploadError(errors.New("the provider answered before it had the whole file"))
	}
	return uploaded, nil
}

// keepClaim renews the claim until stop is called. The returned context ends
// when the claim is lost, because another request then uploads the file.
func (u providerUpload) keepClaim(ctx context.Context) (_ context.Context, stop func()) {
	return KeepLease(ctx, uploadLeaseRenewal, store.ErrFileMaterializationClaimLost, func(ctx context.Context) error {
		ctx, done := context.WithTimeout(ctx, uploadSaveLimit)
		defer done()
		return u.Store.RenewFileProviderMaterialization(ctx, u.claim.ClaimID, u.claim.PolarisID, u.claim.Namespace, time.Now().UTC().Add(uploadLease))
	})
}

// KeepLease renews a lease until stop is called. The returned context ends with
// lost as its cause when that is what renew returns. Other errors are temporary:
// the next renewal can still come in time.
func KeepLease(ctx context.Context, interval time.Duration, lost error, renew func(ctx context.Context) error) (_ context.Context, stop func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		for sleep(ctx, interval) == nil {
			if err := renew(ctx); errors.Is(err, lost) {
				cancel(lost)
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

func (u providerUpload) handleFor(uploaded *modality.ProviderFileHandle) *store.FileProviderHandle {
	return &store.FileProviderHandle{
		PolarisID: u.claim.PolarisID, Provider: u.claim.Provider, Namespace: u.claim.Namespace, CleanupScope: u.claim.CleanupScope,
		ModelID: u.claim.ModelID, Operation: u.claim.Operation, Purpose: u.claim.Purpose,
		ProviderFileID: uploaded.ProviderFileID, SizeBytes: u.file.Size, MimeType: cmp.Or(strings.TrimSpace(uploaded.MimeType), u.file.MimeType),
		ExpiresAt: uploaded.ExpiresAt, CreatedAt: time.Now().UTC(),
	}
}

// commit makes the uploaded file the one that all requests use, unless the file
// was deleted meanwhile.
func (u providerUpload) commit(ctx context.Context, handle *store.FileProviderHandle) (*store.FileProviderHandle, error) {
	var result store.FileProviderMaterializationResult
	err := saveOutcome(ctx, func(ctx context.Context) (err error) {
		result, err = u.Store.CommitFileProviderMaterialization(ctx, u.claim.ClaimID, *handle, time.Now().UTC())
		return err
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		u.deleteNow(ctx, handle, err)
		return nil, fileStoreError(err)
	case err != nil:
		// The file must stay at the provider, because it may be in use.
		slog.ErrorContext(ctx, "a file at a provider may not have been recorded", "file_id", handle.PolarisID,
			"provider", handle.Provider, "provider_file_id", handle.ProviderFileID, "error", failureReason(err))
		return nil, err
	case result.Winner != nil:
		return result.Winner, nil
	}
	// The file was deleted during the upload, or the claim was lost.
	if _, err := u.Store.GetFileMetadataForProject(ctx, u.file.PolarisID, u.file.ProjectID); err != nil {
		return nil, fileStoreError(err)
	}
	return nil, uploadError(store.ErrFileMaterializationClaimLost)
}

// discard makes sure that a provider file that nobody will use gets deleted.
func (u providerUpload) discard(ctx context.Context, handle *store.FileProviderHandle) {
	err := saveOutcome(ctx, func(ctx context.Context) error {
		return u.Store.AbandonFileProviderMaterialization(ctx, u.claim.ClaimID, *handle, time.Now().UTC())
	})
	if err != nil && u.deleteNow(ctx, handle, err) {
		u.releaseClaim(ctx)
	}
}

// deleteNow deletes a provider file that the database cannot remember for
// cause.
func (u providerUpload) deleteNow(ctx context.Context, handle *store.FileProviderHandle, cause error) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), uploadUndoLimit)
	defer cancel()
	err := u.adapter.Delete(ctx, handle.ProviderFileID)
	if err != nil {
		slog.ErrorContext(ctx, "a file was left at a provider and must be deleted there by hand",
			"file_id", handle.PolarisID, "provider", handle.Provider, "provider_file_id", handle.ProviderFileID,
			"error", failureReason(err), "cause", failureReason(cause))
	}
	return err == nil
}

// releaseClaim lets the next request upload the file at once. If it fails, the
// claim expires.
func (u providerUpload) releaseClaim(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), uploadSaveLimit)
	defer cancel()
	_ = u.Store.ReleaseFileProviderMaterialization(ctx, u.claim.ClaimID, u.claim.PolarisID, u.claim.Namespace)
}

// saveOutcome repeats a store call that may already have succeeded without its
// answer reaching this process. It goes on after the client has left, because
// the provider file exists.
func saveOutcome(ctx context.Context, call func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), uploadSaveLimit)
	defer cancel()
	for pause := uploadPollMin; ; pause *= 2 {
		err := call(ctx)
		if err == nil || errors.Is(err, store.ErrNotFound) || sleep(ctx, pause) != nil {
			return err
		}
	}
}

func sleep(ctx context.Context, pause time.Duration) error {
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// uploadError tells the client about faults of the file, and only that the
// upload failed otherwise.
func uploadError(err error) error {
	if refusal, ok := errors.AsType[*apierror.APIError](err); ok {
		switch refusal.Code {
		case "file_too_large", "file_size_mismatch", "file_processing_failed":
			return refusal
		}
	}
	failed := apierror.NewError(http.StatusBadGateway, "provider_error", "materialization_failed", "file_id", "Provider file materialization failed.")
	failed.Upstream = failureReason(err)
	return failed
}
