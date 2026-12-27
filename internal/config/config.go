// Package config loads, merges, and validates the gateway configuration.
//
// A configuration is a YAML file plus the files it imports. Load merges them,
// expands ${NAME} references, decodes the result over the defaults, applies the
// POLARIS_* environment variables, completes the models from the provider
// catalog, and checks every rule. It reports all problems together, each with
// the file and line the operator wrote.
package config

import (
	"net"
	"os"
	"strconv"
	"strings"
)

// Config is the effective configuration of one gateway process.
//
// The yaml tag of a field is its key in the enclosing map. A dot descends into
// a nested map: a field tagged "credentials.api_key" is read from the key
// api_key of the map credentials.
type Config struct {
	Deployment    DeploymentConfig       `yaml:"runtime.deployment"`
	Server        ServerConfig           `yaml:"runtime.server"`
	Auth          AuthConfig             `yaml:"runtime.auth"`
	Store         StoreConfig            `yaml:"runtime.store"`
	Cache         CacheConfig            `yaml:"runtime.cache"`
	ControlPlane  ControlPlaneConfig     `yaml:"runtime.control_plane"`
	Tools         ToolsConfig            `yaml:"runtime.tools"`
	MCP           MCPConfig              `yaml:"runtime.mcp"`
	Files         FilesConfig            `yaml:"runtime.files"`
	Pricing       PricingConfig          `yaml:"runtime.pricing"`
	Observability ObservabilityConfig    `yaml:"runtime.observability"`
	Reliability   ReliabilityConfig      `yaml:"runtime.reliability"`
	Guardrails    GuardrailsConfig       `yaml:"runtime.guardrails"`
	Security      SecurityConfig         `yaml:"runtime.security"`
	Manifests     ProviderManifestConfig `yaml:"runtime.provider_manifests"`
	Routing       RoutingConfig          `yaml:"routing"`
	// Providers holds the enabled providers. Load builds it from the providers
	// section and the model catalog.
	Providers map[string]ProviderConfig `yaml:"-"`
}

// Default returns the configuration used for every setting that no file and no
// environment variable provides.
func Default() Config {
	return Config{
		Deployment:    DeploymentConfig{Profile: DeploymentEvaluation, Environment: "local"},
		Server:        defaultServer(),
		Auth:          defaultAuth(),
		Security:      SecurityConfig{TokenSigning: KeySetConfig{Keys: map[string]string{}}},
		ControlPlane:  defaultControlPlane(),
		Store:         defaultStore(),
		Cache:         defaultCache(),
		Files:         defaultFiles(),
		Pricing:       PricingConfig{ReloadIntervalSeconds: 30},
		Observability: defaultObservability(),
		Reliability:   defaultReliability(),
		Manifests: ProviderManifestConfig{
			Contexts:     map[string]ProviderManifestContext{},
			ModelDigests: map[string]string{},
		},
		Routing: RoutingConfig{
			Aliases:   map[string]string{},
			Selectors: map[string]RoutingSelector{},
		},
		Providers: map[string]ProviderConfig{},
	}
}

// Address returns the host:port address of the public listener.
func (c Config) Address() string {
	return net.JoinHostPort(strings.Trim(c.Server.Host, "[]"), strconv.Itoa(c.Server.Port))
}

// DefaultConfigPath returns the file named by POLARIS_CONFIG, or the path of
// the configuration that ships with the repository.
func DefaultConfigPath() string {
	if path := os.Getenv("POLARIS_CONFIG"); path != "" {
		return path
	}
	return "./config/polaris.yaml"
}
