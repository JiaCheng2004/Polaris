package runtime

import (
	"sync"
	"sync/atomic"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

// Snapshot is one configuration and what was built from it. A reload replaces the
// snapshot as a whole, so a request that keeps to its own sees no change.
type Snapshot struct {
	Config     *config.Config // never nil
	Registry   *provider.Registry
	Pricing    pricing.Estimator
	StaticKeys map[string]config.StaticKeyConfig // by hash
}

// Holder has the snapshot that new requests get.
type Holder struct {
	current atomic.Pointer[Snapshot]
	mu      sync.Mutex // held while a snapshot is replaced
}

// NewHolder starts with the prices that are part of the program.
func NewHolder(cfg *config.Config, registry *provider.Registry) *Holder {
	return NewHolderWithPricing(cfg, registry, pricing.Default())
}

func NewHolderWithPricing(cfg *config.Config, registry *provider.Registry, prices pricing.Estimator) *Holder {
	holder := &Holder{}
	holder.SwapWithPricing(cfg, registry, prices)
	return holder
}

// Current returns nil if h is nil.
func (h *Holder) Current() *Snapshot {
	if h == nil {
		return nil
	}
	return h.current.Load()
}

// Swap replaces the configuration and keeps the prices.
func (h *Holder) Swap(cfg *config.Config, registry *provider.Registry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.current.Store(newSnapshot(cfg, registry, h.current.Load().Pricing))
}

func (h *Holder) SwapWithPricing(cfg *config.Config, registry *provider.Registry, prices pricing.Estimator) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.current.Store(newSnapshot(cfg, registry, prices))
}

// SwapPricing replaces the prices and keeps the configuration.
func (h *Holder) SwapPricing(prices pricing.Estimator) {
	h.mu.Lock()
	defer h.mu.Unlock()
	current := h.current.Load()
	h.current.Store(newSnapshot(current.Config, current.Registry, prices))
}

func newSnapshot(cfg *config.Config, registry *provider.Registry, prices pricing.Estimator) *Snapshot {
	keys := make(map[string]config.StaticKeyConfig, len(cfg.Auth.StaticKeys))
	for _, key := range cfg.Auth.StaticKeys {
		keys[key.KeyHash] = key
	}
	return &Snapshot{Config: cfg, Registry: registry, Pricing: prices, StaticKeys: keys}
}
