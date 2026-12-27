package sqlstore

import (
	"context"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

// CheckIdempotencyKey returns the stored response of a key that has not expired.
func (c Common) CheckIdempotencyKey(ctx context.Context, key, owner, endpoint string) (*store.IdempotencyKey, bool, error) {
	record, err := Find(ctx, c.db, "look up idempotency key", ScanIdempotencyKey, `
		SELECT "key", project_id, endpoint, request_hash, response_status, response_body, created_at, expires_at
		FROM idempotency_keys
		WHERE "key" = $1 AND project_id = $2 AND endpoint = $3 AND expires_at > $4
	`, key, owner, endpoint, Time(time.Now()))
	return record, record != nil, err
}

// PutIdempotencyKey keeps the first response for a key and deletes the expired
// ones.
func (c Common) PutIdempotencyKey(ctx context.Context, record store.IdempotencyKey) error {
	if _, err := Exec(ctx, c.db, "purge idempotency keys",
		`DELETE FROM idempotency_keys WHERE expires_at <= $1`, Time(time.Now())); err != nil {
		return err
	}
	_, err := Exec(ctx, c.db, "store idempotency key", `
		INSERT INTO idempotency_keys ("key", project_id, endpoint, request_hash, response_status, response_body, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT ("key", project_id, endpoint) DO NOTHING
	`, record.Key, record.Owner, record.Endpoint, record.RequestHash, record.ResponseStatus, record.ResponseBody,
		TimeOrNow(record.CreatedAt), Time(record.ExpiresAt))
	return err
}
