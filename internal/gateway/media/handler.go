// Package media serves the endpoints that make one provider call for an answer that
// is not a conversation: embeddings, images, speech, and transcripts.
package media

import (
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/responsecache"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
)

type Deps struct {
	endpoint.Deps
	Cache cache.Cache // may be nil
}

type Handler struct {
	deps  endpoint.Deps
	cache *responsecache.Cache
}

func New(deps Deps) *Handler {
	return &Handler{deps: deps.Deps, cache: responsecache.New(deps.Runtime, deps.Cache)}
}
