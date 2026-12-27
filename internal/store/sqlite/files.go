package sqlite

import (
	"context"
	"database/sql"

	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/internal/sqlstore"
)

const (
	selectFile = `SELECT ` + fileIdentity + `inline_bytes` + fileDetails + ` FROM files`
	// selectFileMetadata leaves the content in the database.
	selectFileMetadata = `SELECT ` + fileIdentity + `NULL` + fileDetails + ` FROM files`

	fileIdentity = `polaris_id, '', project_id, key_id, sha256, size, mime_type,
		original_filename, purpose, `
	fileDetails = `, inline_bytes IS NOT NULL, COALESCE(blob_key, ''), blob_namespace, metadata_json, lifecycle_state,
		created_at, expires_at, deleted_at`
)

// CreateFile stores a file whose content is in the database.
func (s *Store) CreateFile(ctx context.Context, file store.File) error {
	file.LifecycleState = store.FileLifecycleActive
	return sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		return admitFile(ctx, tx, file)
	})
}

// admitFile inserts a file if the quotas of its project allow it. Transactions
// hold the write lock from the start, so parallel uploads cannot exceed a quota
// together.
func admitFile(ctx context.Context, tx *sql.Tx, file store.File) error {
	if _, err := sqlstore.Get(ctx, tx, "look up project of file", sqlstore.Scalar[string],
		`SELECT id FROM projects WHERE id = $1`, file.ProjectID); err != nil {
		return err
	}
	usage, err := sqlstore.Get(ctx, tx, "read file usage", sqlstore.ScanFileUsage, `
		SELECT COALESCE(SUM(size), 0), COUNT(*), COALESCE(SUM(size) FILTER (WHERE lifecycle_state = 'staging'), 0)
		FROM files
		WHERE project_id = $1 AND lifecycle_state IN ('active', 'staging')
	`, file.ProjectID)
	if err != nil {
		return err
	}
	if err := usage.Admit(file); err != nil {
		return err
	}
	_, err = sqlstore.Exec(ctx, tx, "insert file", `
		INSERT INTO files (polaris_id, project_id, key_id, sha256, size, mime_type, original_filename,
			purpose, inline_bytes, blob_key, blob_namespace, metadata_json, lifecycle_state, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
	`, file.PolarisID, file.ProjectID, file.KeyID, file.Sha256, file.Size, file.MimeType,
		file.OriginalFilename, string(file.Purpose), sqlstore.NullBytes(file.InlineBytes),
		sqlstore.NullString(file.BlobKey), file.BlobNamespace, sqlstore.Metadata(file.Metadata), string(file.LifecycleState),
		sqlstore.TimeOrNow(file.CreatedAt), sqlstore.NullTime(file.ExpiresAt))
	return err
}

// GetFileForProject returns a file with its content, if that is in the database.
func (s *Store) GetFileForProject(ctx context.Context, polarisID, projectID string) (*store.File, error) {
	return sqlstore.Get(ctx, s.db, "get file", sqlstore.ScanFile,
		selectFile+` WHERE polaris_id = $1 AND project_id = $2 AND lifecycle_state = 'active'`, polarisID, projectID)
}

// GetFileMetadataForProject returns a file without its content.
func (s *Store) GetFileMetadataForProject(ctx context.Context, polarisID, projectID string) (*store.File, error) {
	return sqlstore.Get(ctx, s.db, "get file metadata", sqlstore.ScanFile,
		selectFileMetadata+` WHERE polaris_id = $1 AND project_id = $2 AND lifecycle_state = 'active'`, polarisID, projectID)
}

// ListFiles returns the newest files first, because file IDs grow with time.
func (s *Store) ListFiles(ctx context.Context, request store.FileFilter) ([]store.File, error) {
	filter := sqlstore.ProjectFilter(request.ProjectID)
	filter.Add("lifecycle_state = 'active'")
	if request.Purpose != "" {
		filter.Add("purpose = %s", string(request.Purpose))
	}
	if request.AfterID != "" {
		filter.Add("polaris_id < %s", request.AfterID)
	}
	query := selectFileMetadata + filter.Where() + ` ORDER BY polaris_id DESC LIMIT ` + filter.Bind(sqlstore.FilePage(request.Limit))
	return sqlstore.List(ctx, s.db, "list files", sqlstore.ScanFile, query, filter.Args...)
}

// SumProjectFileBytes adds up the sizes of the active files of a project.
func (s *Store) SumProjectFileBytes(ctx context.Context, projectID string) (int64, error) {
	return sqlstore.Scalar[int64](s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(size), 0) FROM files WHERE project_id = $1 AND lifecycle_state = 'active'`, projectID))
}

// CountProjectFiles counts the active files of a project.
func (s *Store) CountProjectFiles(ctx context.Context, projectID string) (int64, error) {
	return sqlstore.Scalar[int64](s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM files WHERE project_id = $1 AND lifecycle_state = 'active'`, projectID))
}

// fileState returns where a file is between its upload and its deletion.
func fileState(ctx context.Context, tx *sql.Tx, polarisID string) (store.FileLifecycleState, error) {
	state, err := sqlstore.Get(ctx, tx, "read file state", sqlstore.Scalar[store.FileLifecycleState],
		`SELECT lifecycle_state FROM files WHERE polaris_id = $1`, polarisID)
	if err != nil {
		return "", err
	}
	return *state, nil
}
