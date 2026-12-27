package config

import (
	"net/url"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/wildcard"
)

func validateRouting(s section, routing RoutingConfig, maxAttempts int) {
	for alias, target := range routing.Aliases {
		s.check(alias != "", "aliases", "must not contain an empty name")
		s.check(target != "", join("aliases", alias), "must not be empty")
	}
	for alias, selector := range routing.Selectors {
		s.check(alias != "", "selectors", "must not contain an empty name")
		validateSelector(s.at("selectors").at(alias), selector)
	}
	for index, rule := range routing.Fallbacks {
		validateFallback(s.at(item("fallbacks", index)), rule, maxAttempts)
	}
	for index, policy := range routing.Policies {
		validateRoutePolicy(s.at(item("policies", index)), policy, maxAttempts)
	}
}

func validateSelector(s section, selector RoutingSelector) {
	s.check(selector.Modality.Valid(), "modality", "%q is invalid", selector.Modality)
	validateCapabilities(s, selector.Capabilities)
	for index, status := range selector.Statuses {
		s.oneOf(item("statuses", index), status, "ga", "preview", "experimental")
	}
	noDuplicates(s, "statuses", selector.Statuses)
	for index, class := range selector.VerificationClasses {
		s.oneOf(item("verification_classes", index), class, "strict", "opt_in", "skipped")
	}
	noDuplicates(s, "verification_classes", selector.VerificationClasses)
	for key, names := range map[string][]string{
		"providers": selector.Providers, "exclude_providers": selector.ExcludeProviders, "prefer": selector.Prefer,
	} {
		s.noBlanks(key, names)
		noDuplicates(s, key, names)
	}
	if selector.CostTier != "" {
		s.oneOf("cost_tier", selector.CostTier, modality.CostTierLow, modality.CostTierBalanced, modality.CostTierPremium)
	}
	if selector.LatencyTier != "" {
		s.oneOf("latency_tier", selector.LatencyTier, modality.LatencyTierFast, modality.LatencyTierBalanced, modality.LatencyTierBestQuality)
	}
}

func validateCapabilities(s section, capabilities []modality.Capability) {
	for index, capability := range capabilities {
		s.check(capability.Valid(), item("capabilities", index), "%q is invalid", capability)
	}
	noDuplicates(s, "capabilities", capabilities)
}

func validateFallback(s section, rule FallbackRule, maxAttempts int) {
	s.check(isCanonicalModelID(rule.From), "from", "must be a canonical provider/model id")
	s.check(len(rule.To) > 0, "to", "must contain at least one canonical provider/model id")
	s.check(len(rule.To) < maxAttempts, "to", "defines more candidates than reliability.attempt_budget.max_attempts can admit")
	for index, target := range rule.To {
		s.check(isCanonicalModelID(target), item("to", index), "must be a canonical provider/model id")
	}
	noDuplicates(s, "to", rule.To)
}

func isCanonicalModelID(value string) bool {
	provider, model, ok := strings.Cut(value, "/")
	return ok && provider != "" && model != ""
}

func validateRoutePolicy(s section, policy RoutePolicy, maxAttempts int) {
	if policy.Match.Model != "" {
		validatePattern(s, "match.model", policy.Match.Model)
	}
	if kind := modality.Modality(policy.Match.Modality); kind != "" {
		s.check(kind.Valid(), "match.modality", "%q is invalid", kind)
	}
	if policy.Strategy != "" {
		s.oneOf("strategy", policy.Strategy, "static", "round_robin", "least_latency", "cost_optimized", "adaptive")
	}
	weights := policy.Weights
	s.check(weights.Success >= 0 && weights.Latency >= 0 && weights.Cost >= 0, "weights", "must not contain negative values")
	s.notNegative("hedge.delay_ms", int64(policy.Hedge.DelayMs))
	s.notNegative("hedge.max_extra", int64(policy.Hedge.MaxExtra))
	s.check(policy.Hedge.MaxExtra < maxAttempts, "hedge.max_extra", "exceeds reliability.attempt_budget.max_attempts")
}

func validatePattern(s section, key, pattern string) {
	if err := wildcard.Validate(pattern); err != nil {
		s.check(false, key, "is invalid: %v", err)
	}
}

func validateGuardrails(s section, guardrails GuardrailsConfig, profile DeploymentProfile) {
	s.check(!guardrails.Enabled || len(guardrails.Policies) > 0, "policies", "must contain at least one policy when guardrails.enabled=true")
	names := map[string]bool{}
	for index, policy := range guardrails.Policies {
		s := s.at(item("policies", index))
		s.check(policy.Name != "", "name", "is required")
		s.check(policy.Name == "" || !names[policy.Name], "name", "%q is duplicated", policy.Name)
		names[policy.Name] = true
		s.oneOf("phase", policy.Phase, "request", "response", "both")
		s.oneOf("action", policy.Action, "observe", "redact", "block")
		s.oneOf("fail_mode", policy.FailMode, "open", "closed")
		if policy.Match.Model == "" {
			s.check(false, "match.model", "is required; use * for all models")
		} else {
			validatePattern(s, "match.model", policy.Match.Model)
		}
		s.check(len(policy.Detectors) > 0, "detectors", "must contain at least one detector")
		for detector, options := range policy.Detectors {
			validateDetector(s.at("detectors").at(detector), detector, options, profile)
		}
	}
}

var (
	piiTypes    = []string{"email", "phone", "ssn", "credit_card", "ipv4", "ipv6", "iban"}
	secretTypes = []string{"aws_access_key", "github_pat", "slack_token", "openai_api_key", "anthropic_api_key", "google_api_key", "jwt", "pem", "gcp_sa", "high_entropy"}
)

func validateDetector(s section, name string, detector GuardrailDetectorConfig, profile DeploymentProfile) {
	production := profile == DeploymentProduction
	switch name {
	case "pii":
		validateDetectorOptions(s, detector, "types")
		validateDetectorTypes(s, detector.Types, piiTypes)
	case "secrets":
		validateDetectorOptions(s, detector, "types")
		validateDetectorTypes(s, detector.Types, secretTypes)
	case "prompt_injection":
		validateDetectorOptions(s, detector, "threshold")
		s.check(detector.Threshold >= 0 && detector.Threshold <= 1, "threshold", "must be between 0 and 1")
	case "content":
		validateDetectorOptions(s, detector, "terms")
		s.check(len(detector.Terms) > 0, "terms", "must contain at least one literal term")
		s.noBlanks("terms", detector.Terms)
		noDuplicates(s, "terms", detector.Terms)
	case "webhook":
		validateDetectorOptions(s, detector, "url", "timeout_ms")
		validateDetectorTimeout(s, detector)
		address, err := url.Parse(detector.URL)
		if err != nil || address.Host == "" || address.User != nil || (address.Scheme != "http" && address.Scheme != "https") {
			s.check(false, "url", "must be an absolute http(s) URL without userinfo")
			return
		}
		s.check(!production || address.Scheme == "https", "url", "must use https in production")
	case "llm_judge":
		validateDetectorOptions(s, detector, "model", "prompt", "timeout_ms")
		validateDetectorTimeout(s, detector)
		s.check(strings.Contains(detector.Model, "/"), "model", "must be a canonical provider/model id")
		s.check(!production, "", "is unavailable in production until judge calls participate in project admission and usage accounting")
	default:
		s.check(false, "", "is an unknown detector; expected pii, secrets, prompt_injection, content, webhook, or llm_judge")
	}
}

// validateDetectorOptions rejects options that the detector would ignore.
func validateDetectorOptions(s section, detector GuardrailDetectorConfig, supported ...string) {
	for option, set := range map[string]bool{
		"types":      len(detector.Types) > 0,
		"terms":      len(detector.Terms) > 0,
		"threshold":  detector.Threshold != 0,
		"url":        detector.URL != "",
		"timeout_ms": detector.TimeoutMs != 0,
		"model":      detector.Model != "",
		"prompt":     detector.Prompt != "",
	} {
		s.check(!set || slices.Contains(supported, option), option, "is not supported by this detector")
	}
}

func validateDetectorTypes(s section, types, allowed []string) {
	for index, value := range types {
		s.oneOf(item("types", index), value, allowed...)
	}
	noDuplicates(s, "types", types)
}

func validateDetectorTimeout(s section, detector GuardrailDetectorConfig) {
	s.check(detector.TimeoutMs >= 1 && detector.TimeoutMs <= 30_000, "timeout_ms", "must be between 1 and 30000")
}

func validateMCP(s section, mcp MCPConfig, profile DeploymentProfile) {
	for index, method := range mcp.Auth {
		s.oneOf(item("auth", index), method, "api_key", "oauth")
	}
	noDuplicates(s, "auth", mcp.Auth)
	s = s.at("oauth")
	s.notNegative("jwks_cache_ttl", int64(mcp.OAuth.JWKSCacheTTL))
	if !slices.Contains(mcp.Auth, "oauth") {
		return
	}
	// Tokens name these URLs as audience and issuer, so they must match exactly.
	exactURL := func(key, value string) {
		s.check(value != "", key, "is required when oauth authentication is enabled")
		s.serviceURL(key, value, profile, "http", "https")
	}
	exactURL("resource_uri", mcp.OAuth.ResourceURI)
	s.check(len(mcp.OAuth.AuthorizationServers) > 0, "authorization_servers", "must not be empty when oauth authentication is enabled")
	for index, server := range mcp.OAuth.AuthorizationServers {
		exactURL(item("authorization_servers", index), server)
	}
	noDuplicates(s, "authorization_servers", mcp.OAuth.AuthorizationServers)
}
