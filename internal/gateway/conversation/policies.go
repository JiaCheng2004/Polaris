package conversation

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/guardrails"
)

// policyCompiler compiles the guardrail policies of a configuration once.
type policyCompiler struct {
	options guardrails.Options
	latest  atomic.Pointer[compiledPolicies]
}

type compiledPolicies struct {
	config *config.Config
	set    *guardrails.Set
}

// compile returns the policies of a configuration. A request must not be served
// without the policies that the operator wants, so an error has to end it.
func (p *policyCompiler) compile(cfg *config.Config) (*guardrails.Set, error) {
	if known := p.latest.Load(); known != nil && known.config == cfg {
		return known.set, nil
	}
	set, err := guardrails.Compile(chatPolicies(cfg.Guardrails), p.options)
	if err != nil {
		return nil, fmt.Errorf("compile guardrail policies: %w", err)
	}
	p.latest.Store(&compiledPolicies{config: cfg, set: set})
	return set, nil
}

func chatPolicies(settings config.GuardrailsConfig) []guardrails.Policy {
	if !settings.Enabled {
		return nil
	}
	var policies []guardrails.Policy
	for _, policy := range settings.Policies {
		compiled := guardrails.Policy{
			Name:     policy.Name,
			Phase:    guardrails.Phase(cmp.Or(policy.Phase, string(guardrails.PhaseBoth))),
			Action:   guardrails.Action(cmp.Or(policy.Action, string(guardrails.ActionObserve))),
			FailMode: policy.FailMode,
			Model:    policy.Match.Model,
		}
		for _, name := range slices.Sorted(maps.Keys(policy.Detectors)) {
			detector := policy.Detectors[name]
			compiled.Detectors = append(compiled.Detectors, guardrails.DetectorSpec{
				Name:      name,
				Types:     detector.Types,
				Terms:     detector.Terms,
				Threshold: detector.Threshold,
				URL:       detector.URL,
				TimeoutMs: detector.TimeoutMs,
				Model:     detector.Model,
				Prompt:    detector.Prompt,
			})
		}
		policies = append(policies, compiled)
	}
	return policies
}
