package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

// EvaluationIdempotencyStore keeps the responses to submissions in the evaluation modes.
// Project mode uses the durable repository instead.
type EvaluationIdempotencyStore interface {
	CheckIdempotencyKey(ctx context.Context, key, owner, endpoint string) (*store.IdempotencyKey, bool, error)
	PutIdempotencyKey(ctx context.Context, response store.IdempotencyKey) error
}

// evaluationIdempotency makes a repeated submission wait for the first one, whose response
// it then gets. Only one process knows about the wait, and a process that ends during a
// submission forgets it: the durable repository is there for those who need more.
func evaluationIdempotency(c *gin.Context, cfg *config.Config, keys EvaluationIdempotencyStore, locks *keyLocks, recorder *metrics.Recorder, endpoint string) {
	key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if key == "" {
		c.Next()
		return
	}
	body, ok := bufferRequestBody(c)
	if !ok {
		return
	}
	sum := sha256.Sum256(body)
	requestHash := hex.EncodeToString(sum[:])
	owner := GetAuthContext(c).KeyID // to whom the job will belong
	ctx := c.Request.Context()
	release, err := locks.acquire(ctx, owner+"\x00"+key)
	switch {
	case errors.Is(err, context.Canceled):
		httputil.WriteError(c, apierror.Disconnected(err))
		return
	case err != nil:
		writeIdempotencyInProgress(c)
		return
	}
	defer release()

	existing, found, err := keys.CheckIdempotencyKey(ctx, key, owner, endpoint)
	if err != nil {
		writeIdempotencyUnavailable(c, endpoint, err)
		return
	}
	if found {
		if existing.RequestHash != requestHash {
			writeIdempotencyConflict(c)
			return
		}
		c.Header("Idempotency-Replayed", "true")
		c.Data(existing.ResponseStatus, "application/json", existing.ResponseBody)
		recorder.IncIdempotentReplay(endpoint)
		c.Abort()
		return
	}

	capture := &idemCapture{ResponseWriter: c.Writer}
	c.Writer = capture
	c.Next()

	status := capture.Status()
	if !capture.answered() || status < http.StatusOK || status >= http.StatusMultipleChoices {
		return
	}
	finalizeContext, cancel := idempotencyFinalizeContext(ctx)
	defer cancel()
	now := time.Now().UTC()
	if err := keys.PutIdempotencyKey(finalizeContext, store.IdempotencyKey{
		Key:            key,
		Owner:          owner,
		Endpoint:       endpoint,
		RequestHash:    requestHash,
		ResponseStatus: status,
		ResponseBody:   capture.body.Bytes(),
		CreatedAt:      now,
		ExpiresAt:      now.Add(idempotencyRetention(cfg)),
	}); err != nil {
		slog.ErrorContext(ctx, "idempotent response could not be stored", "endpoint", endpoint, "key_id", owner, "error", err)
	}
}

// keyLocks lets one request at a time have a key.
type keyLocks struct {
	mu    sync.Mutex
	locks map[string]*keyLock // of the keys that a request has or waits for
}

type keyLock struct {
	held  chan struct{} // full while a request has the key
	users int
}

func newKeyLocks() *keyLocks {
	return &keyLocks{locks: map[string]*keyLock{}}
}

// acquire waits for a key until ctx ends.
func (k *keyLocks) acquire(ctx context.Context, key string) (release func(), err error) {
	k.mu.Lock()
	lock := k.locks[key]
	if lock == nil {
		lock = &keyLock{held: make(chan struct{}, 1)}
		k.locks[key] = lock
	}
	lock.users++
	k.mu.Unlock()

	leave := func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if lock.users--; lock.users == 0 {
			delete(k.locks, key)
		}
	}
	select {
	case lock.held <- struct{}{}:
		return func() {
			<-lock.held
			leave()
		}, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}
