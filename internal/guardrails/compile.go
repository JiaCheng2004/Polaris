package guardrails

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/wildcard"
)

// Options are the services that remote detectors and metrics need.
type Options struct {
	// Judge answers llm_judge prompts. Without it these detectors fail.
	Judge   Judge
	Metrics MetricsSink
	// NewWebhookClient returns the client for a webhook URL. Nil means a client
	// that refuses private addresses and redirects to another scheme.
	NewWebhookClient func(url string) (HTTPClient, error)
}

// Set holds the policies of one configuration. It is immutable and safe for
// concurrent use. A nil Set has no policies.
type Set struct {
	policies []*policy // sorted by name
	metrics  MetricsSink
}

// policy is a compiled Policy.
type policy struct {
	name       string
	phase      Phase
	action     Action
	failClosed bool
	model      string
	local      []finder
	remote     []remoteDetector
	// longest is the length in characters of the longest term of the content
	// detector. A stream must hold back at least that much.
	longest int
}

// enforces reports whether the policy can change or stop the content.
func (p *policy) enforces() bool {
	return p.action != ActionObserve || p.failClosed && len(p.remote) > 0
}

// remoteDetector sends the texts to another service.
type remoteDetector struct {
	name    string
	timeout time.Duration
	classifier
}

// Compile prepares policies for use. It fails on a policy that cannot work as
// written. A remote detector without a URL, model or Judge is accepted, and fails
// when it is used.
func Compile(policies []Policy, options Options) (*Set, error) {
	set := &Set{metrics: options.Metrics}
	if set.metrics == nil {
		set.metrics = noMetrics{}
	}
	webhooks := webhookClients{create: options.NewWebhookClient}
	for _, source := range policies {
		compiled, err := compilePolicy(source, options.Judge, &webhooks)
		if err != nil {
			return nil, fmt.Errorf("guardrail policy %q: %w", source.Name, err)
		}
		set.policies = append(set.policies, compiled)
	}
	slices.SortFunc(set.policies, func(a, b *policy) int { return cmp.Compare(a.name, b.name) })
	for i := 1; i < len(set.policies); i++ {
		if name := set.policies[i].name; name == set.policies[i-1].name {
			return nil, fmt.Errorf("guardrail policy %q is defined twice", name)
		}
	}
	return set, nil
}

func compilePolicy(source Policy, judge Judge, webhooks *webhookClients) (*policy, error) {
	switch source.Phase {
	case PhaseRequest, PhaseResponse, PhaseBoth:
	default:
		return nil, fmt.Errorf("unknown phase %q", source.Phase)
	}
	if source.Action.strength() == 0 {
		return nil, fmt.Errorf("unknown action %q", source.Action)
	}
	switch source.FailMode {
	case "", FailOpen, FailClosed:
	default:
		return nil, fmt.Errorf("unknown fail mode %q", source.FailMode)
	}
	if source.Model != "" {
		if err := wildcard.Validate(source.Model); err != nil {
			return nil, err
		}
	}
	compiled := &policy{
		name:       source.Name,
		phase:      source.Phase,
		action:     source.Action,
		failClosed: source.FailMode == FailClosed,
		model:      source.Model,
	}
	for _, spec := range source.Detectors {
		if err := compiled.addDetector(spec, judge, webhooks); err != nil {
			return nil, err
		}
	}
	return compiled, nil
}

func (p *policy) addDetector(spec DetectorSpec, judge Judge, webhooks *webhookClients) error {
	newRule := func(typ string) *rule { return &rule{policy: p, detector: spec.Name, typ: typ} }
	var find finder
	var err error
	switch spec.Name {
	case "pii":
		find, err = newTypedFinder(piiTypes, spec.Types, newRule)
	case "secrets":
		find, err = newTypedFinder(secretTypes, spec.Types, newRule)
	case "prompt_injection":
		find = newInjectionFinder(spec.Threshold, newRule)
	case "content":
		longest := 0
		find, longest = newTermFinder(spec.Terms, newRule("term"))
		p.longest = max(p.longest, longest)
	case "webhook":
		p.addRemote(spec, webhooks.classifier(spec.URL))
		return nil
	case "llm_judge":
		p.addRemote(spec, newJudgeClassifier(judge, spec.Model, spec.Prompt))
		return nil
	default:
		return fmt.Errorf("unknown detector %q", spec.Name)
	}
	if err != nil {
		return fmt.Errorf("detector %s: %w", spec.Name, err)
	}
	p.local = append(p.local, find)
	return nil
}

func (p *policy) addRemote(spec DetectorSpec, c classifier) {
	timeout := defaultRemoteTimeout
	if spec.TimeoutMs > 0 {
		timeout = min(time.Duration(spec.TimeoutMs)*time.Millisecond, maxRemoteTimeout)
	}
	p.remote = append(p.remote, remoteDetector{name: spec.Name, timeout: timeout, classifier: c})
}

// Select returns the policies that apply to a phase and to at least one of the
// given names of the model, or nil if there are none. All methods of a nil
// Selection work and cost nothing.
func (s *Set) Select(phase Phase, models ...string) *Selection {
	if s == nil {
		return nil
	}
	var selected []*policy
	for _, p := range s.policies {
		if p.phase.covers(phase) && p.matches(models) {
			selected = append(selected, p)
		}
	}
	return s.selection(phase, selected)
}

func (p *policy) matches(models []string) bool {
	return p.model == "" || slices.ContainsFunc(models, func(model string) bool {
		return wildcard.Match(p.model, model)
	})
}

// selection returns nil for an empty list of policies.
func (s *Set) selection(phase Phase, policies []*policy) *Selection {
	if len(policies) == 0 {
		return nil
	}
	return &Selection{set: s, phase: phase, policies: policies}
}

// Selection is the part of a Set that applies to one phase of one request.
type Selection struct {
	set      *Set
	phase    Phase
	policies []*policy
}

// Enforces reports whether the selection can redact or block. If not, it only
// observes, and the content can be passed on before it is evaluated.
func (s *Selection) Enforces() bool {
	return s != nil && slices.ContainsFunc(s.policies, (*policy).enforces)
}

// Key identifies the selected policies within their Set: selections with the same
// key treat every content the same way. It is empty for an empty selection.
func (s *Selection) Key() string {
	if s == nil {
		return ""
	}
	names := make([]string, len(s.policies))
	for i, p := range s.policies {
		names[i] = p.name
	}
	return string(s.phase) + "\x00" + strings.Join(names, "\x00")
}
