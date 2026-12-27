// Package responsecache answers a repeated request with the stored response to
// the first one, for operations whose result depends on the request alone.
package responsecache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	cachepkg "github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Header tells callers whether a cache answered them.
const Header = "X-Polaris-Cache"

// Bypass marks a response that no cache was asked for.
func Bypass(c *gin.Context) { c.Header(Header, "bypass") }

// formatVersion belongs to every key. It has to change with the stored format and
// with anything that alters what a key stands for.
const formatVersion = "v4"

// maxBodyBytes is the size up to which a response is stored. Without it the limit
// on the number of entries would not limit the memory they take.
const maxBodyBytes = 1 << 20

// Cache stores responses. A nil Cache stores nothing.
type Cache struct {
	runtime *gwruntime.Holder
	backend cachepkg.Cache
	digest  atomic.Pointer[configDigest]
}

// New returns nil without a backend.
func New(runtime *gwruntime.Holder, backend cachepkg.Cache) *Cache {
	if backend == nil {
		return nil
	}
	return &Cache{runtime: runtime, backend: backend}
}

// Entry is the place for the response to one request. A nil Entry stores nothing.
type Entry struct {
	backend  cachepkg.Cache
	settings config.ResponseCache
	model    provider.Model
	key      string
	capacity string // shared by the entries that one limit applies to
}

type record struct {
	Usage modality.Usage  `json:"usage"`
	Body  json.RawMessage `json:"body"`
}

// Entry returns the place for the response of an operation. The request must
// contain all that the response depends on, except for the model and the
// configuration, which are part of the key already.
func (r *Cache) Entry(c *gin.Context, operation string, model provider.Model, request any) *Entry {
	if r == nil {
		return nil
	}
	snapshot := middleware.RuntimeSnapshot(c, r.runtime)
	if snapshot == nil || !snapshot.Config.Cache.ResponseCache.Enabled {
		return nil
	}
	document, err := json.Marshal(request)
	if err != nil {
		return nil
	}
	namespace, err := r.Namespace(c, snapshot)
	if err != nil {
		return nil
	}
	modelKey := digest([]byte(model.ID))
	return &Entry{
		backend:  r.backend,
		settings: snapshot.Config.Cache.ResponseCache,
		model:    model,
		key:      strings.Join([]string{"resp", formatVersion, namespace, modelKey, operation, digest(document)}, ":"),
		capacity: strings.Join([]string{"resp-capacity", formatVersion, namespace, modelKey}, ":"),
	}
}

// Serve answers the request if its response is stored.
func (e *Entry) Serve(c *gin.Context) bool {
	if e == nil {
		Bypass(c)
		return false
	}
	ctx, span := e.span(c, "cache.lookup")
	defer span.End()
	var stored record
	encoded, found, err := e.backend.Get(ctx, e.key)
	if err == nil && found {
		err = json.Unmarshal([]byte(encoded), &stored)
	}
	if err != nil {
		obs.RecordSpanError(span, err)
	}
	if err != nil || !found {
		span.SetAttributes(attribute.String("polaris.cache_status", "miss"))
		c.Header(Header, "miss")
		return false
	}
	span.SetAttributes(attribute.String("polaris.cache_status", "hit"))
	c.Header(Header, "hit")
	outcome := middleware.RequestOutcome{
		Model: e.model.ID, Provider: e.model.Provider, Modality: e.model.Modality,
		StatusCode: http.StatusOK, CacheStatus: "hit",
	}
	outcome.SetUsage(stored.Usage, false)
	middleware.SetRequestOutcome(c, outcome)
	c.Data(http.StatusOK, "application/json; charset=utf-8", stored.Body)
	return true
}

// Store keeps the response to the request, a JSON document. The cache is an
// optimization, so a failure is reported in the trace only.
func (e *Entry) Store(c *gin.Context, usage modality.Usage, body json.RawMessage) {
	if e == nil || len(body) > maxBodyBytes {
		return
	}
	ctx, span := e.span(c, "cache.store")
	defer span.End()
	encoded, err := json.Marshal(record{Usage: usage, Body: body})
	if err == nil {
		err = e.backend.SetBounded(ctx, e.capacity, e.key, string(encoded), e.settings.TTL, e.settings.MaxEntriesPerModel)
	}
	if err != nil {
		obs.RecordSpanError(span, err)
	}
}

func (e *Entry) span(c *gin.Context, name string) (context.Context, trace.Span) {
	return obs.StartInternalSpan(c.Request.Context(), name,
		attribute.String("polaris.cache_layer", "response_cache"),
		attribute.String("polaris.cache_kind", "exact"),
		attribute.String("polaris.model", e.model.ID),
		attribute.String("polaris.modality", string(e.model.Modality)),
	)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
