package config

import (
	"regexp"
	"slices"
	"strings"
)

// Validate checks a complete configuration and returns every broken rule in one
// error.
func Validate(cfg *Config) error {
	report := newReport()
	validate(cfg, report)
	return report.err()
}

func validate(cfg *Config, report *report) {
	runtime := section{report, "runtime"}
	validateDeployment(runtime.at("deployment"), cfg.Deployment)
	validateServer(runtime.at("server"), cfg.Server)
	validateAuth(runtime.at("auth"), cfg)
	validateTokenSigning(runtime.at("security.token_signing"), cfg)
	validateControlPlane(runtime.at("control_plane"), cfg)
	validateReliability(runtime.at("reliability"), cfg.Reliability)
	validateStore(runtime.at("store"), cfg.Store)
	validateCache(runtime.at("cache"), cfg.Cache)
	validateFiles(runtime, cfg)
	validateHolds(runtime, cfg)
	validateObservability(runtime.at("observability"), cfg.Observability)
	validatePricing(runtime.at("pricing"), cfg.Pricing)
	validateManifests(runtime.at("provider_manifests"), cfg.Manifests)
	validateGuardrails(runtime.at("guardrails"), cfg.Guardrails, cfg.Deployment.Profile)
	validateMCP(runtime.at("mcp"), cfg.MCP, cfg.Deployment.Profile)
	validateRouting(section{report, "routing"}, cfg.Routing, cfg.Reliability.AttemptBudget.MaxAttempts)
	for name, provider := range cfg.Providers {
		validateProvider(section{report, "providers"}.at(name), cfg, name, provider)
	}
	if cfg.Deployment.Profile == DeploymentProduction {
		validateProduction(runtime, cfg)
	}
}

func validateDeployment(s section, deployment DeploymentConfig) {
	s.oneOf("profile", string(deployment.Profile), string(DeploymentEvaluation), string(DeploymentProduction))
	s.check(environmentPattern.MatchString(deployment.Environment),
		"environment", "must be a name of lowercase ASCII letters and digits")
}

var (
	environmentPattern       = regexp.MustCompile(`^[a-z0-9]+$`)
	deploymentIDPattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	pricingDeploymentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	keyHashPattern           = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	dnsLabelPattern          = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

// section is the part of a configuration that a group of rules is about.
type section struct {
	report *report
	path   string
}

func (s section) at(key string) section { return section{s.report, join(s.path, key)} }

func (s section) item(index int) section { return section{s.report, item(s.path, index)} }

// check reports a broken rule about the setting key unless ok is true. The
// condition says what must hold, so that a NaN breaks a range rule instead of
// passing it. An empty key means the section itself.
func (s section) check(ok bool, key, format string, args ...any) {
	if !ok {
		s.report.reject(strings.TrimSuffix(join(s.path, key), "."), format, args...)
	}
}

func (s section) oneOf(key, value string, allowed ...string) {
	last := len(allowed) - 1
	expected := allowed[last]
	if last > 0 {
		expected = strings.Join(allowed[:last], ", ") + " or " + expected
	}
	s.check(slices.Contains(allowed, value), key, "%q is invalid; expected %s", value, expected)
}

func (s section) positive(key string, value int64) {
	s.check(value > 0, key, "must be greater than zero")
}

func (s section) notNegative(key string, value int64) {
	s.check(value >= 0, key, "must not be negative")
}

func (s section) noBlanks(key string, values []string) {
	s.check(!slices.Contains(values, ""), key, "must not contain empty values")
}

func noDuplicates[T ~string](s section, key string, values []T) {
	for index, value := range values {
		s.check(!slices.Contains(values[:index], value), item(key, index), "is a duplicate of %q", value)
	}
}
