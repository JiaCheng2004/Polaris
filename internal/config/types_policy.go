package config

import (
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// RoutingConfig maps requested model names to models and orders the
// alternatives.
type RoutingConfig struct {
	Fallbacks []FallbackRule             `yaml:"fallbacks"`
	Aliases   map[string]string          `yaml:"aliases"`
	Selectors map[string]RoutingSelector `yaml:"selectors"`
	Policies  []RoutePolicy              `yaml:"policies"`
}

// FallbackRule lists the models to try, in order, when one model fails.
type FallbackRule struct {
	From string   `yaml:"from"`
	To   []string `yaml:"to"`
}

// RoutingSelector is an alias that picks a model by its properties.
type RoutingSelector struct {
	Modality            modality.Modality     `yaml:"modality"`
	Capabilities        []modality.Capability `yaml:"capabilities"`
	Providers           []string              `yaml:"providers"`
	ExcludeProviders    []string              `yaml:"exclude_providers"`
	Statuses            []string              `yaml:"statuses"`
	VerificationClasses []string              `yaml:"verification_classes"`
	Prefer              []string              `yaml:"prefer"`
	CostTier            string                `yaml:"cost_tier"`
	LatencyTier         string                `yaml:"latency_tier"`
}

// RoutePolicy selects a routing strategy for requests matching a model pattern
// and optional modality. Without a matching policy (the default), routing is
// "static" — the configured fallback order, unchanged.
type RoutePolicy struct {
	Match    RouteMatch   `yaml:"match"`
	Strategy string       `yaml:"strategy"`
	Weights  RouteWeights `yaml:"weights"`
	Hedge    HedgeConfig  `yaml:"hedge"`
}

// RouteMatch selects requests. In Model, * stands for any text, including "/".
type RouteMatch struct {
	Model    string `yaml:"model"`
	Modality string `yaml:"modality"`
}

// RouteWeights weighs the signals of the adaptive strategy.
type RouteWeights struct {
	Success float64 `yaml:"success"`
	Latency float64 `yaml:"latency"`
	Cost    float64 `yaml:"cost"`
}

// HedgeConfig enables request hedging for idempotent unary chat requests: after
// delay_ms with no response, up to max_extra additional candidates are raced;
// the first success wins and losers are cancelled. Disabled when delay_ms is 0.
type HedgeConfig struct {
	DelayMs  int `yaml:"delay_ms"`
	MaxExtra int `yaml:"max_extra"`
}

// GuardrailsConfig configures the content-safety policy engine. Disabled by
// default; a policy must opt a route in.
type GuardrailsConfig struct {
	Enabled  bool                    `yaml:"enabled"`
	Policies []GuardrailPolicyConfig `yaml:"policies"`
}

// GuardrailPolicyConfig applies detectors to the chat requests or responses of
// the matching models.
type GuardrailPolicyConfig struct {
	Name      string                             `yaml:"name"`
	Phase     string                             `yaml:"phase"`  // request|response|both
	Action    string                             `yaml:"action"` // observe|redact|block
	FailMode  string                             `yaml:"fail_mode"`
	Match     RouteMatch                         `yaml:"match"`
	Detectors map[string]GuardrailDetectorConfig `yaml:"detectors"`
}

// GuardrailDetectorConfig holds the options of all detectors. Validation
// rejects options that the named detector does not use.
type GuardrailDetectorConfig struct {
	Types     []string `yaml:"types"`
	Terms     []string `yaml:"terms"`
	Threshold float64  `yaml:"threshold"`
	URL       string   `yaml:"url"`
	TimeoutMs int      `yaml:"timeout_ms"`
	Model     string   `yaml:"model"`
	Prompt    string   `yaml:"prompt"`
}

// ToolsConfig enables gateway-managed tools.
type ToolsConfig struct {
	Enabled bool `yaml:"enabled"`
}

// MCPConfig configures the MCP endpoint.
type MCPConfig struct {
	Enabled bool           `yaml:"enabled"`
	Auth    []string       `yaml:"auth"` // api_key | oauth (default [api_key])
	OAuth   MCPOAuthConfig `yaml:"oauth"`
}

// MCPOAuthConfig configures the MCP OAuth 2.1 resource server (RFC 9728).
type MCPOAuthConfig struct {
	AuthorizationServers []string      `yaml:"authorization_servers"`
	ResourceURI          string        `yaml:"resource_uri"`
	JWKSCacheTTL         time.Duration `yaml:"jwks_cache_ttl"`
}
