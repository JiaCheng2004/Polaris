// Package guardrails inspects the text of requests and responses and applies
// operator policies to it: observe (report only), redact (mask the matches) or
// block.
//
// Compile turns the configured policies into an immutable Set. Set.Select
// returns the policies for one phase and model; Selection.Evaluate applies them
// to complete texts and Selection.Stream to a text that arrives in pieces.
//
// The package reports where something was found, never the text that was found.
package guardrails

import (
	"fmt"
	"log/slog"
)

// Action is what a policy does when one of its detectors finds something.
type Action string

const (
	// ActionObserve reports the finding and leaves the content unchanged.
	ActionObserve Action = "observe"
	// ActionRedact replaces the match by a marker.
	ActionRedact Action = "redact"
	// ActionBlock rejects the request or response.
	ActionBlock Action = "block"
)

// strength orders actions, so that the strongest one decides.
func (a Action) strength() int {
	switch a {
	case ActionObserve:
		return 1
	case ActionRedact:
		return 2
	case ActionBlock:
		return 3
	default:
		return 0
	}
}

// Phase says whether a policy applies to requests, to responses or to both.
type Phase string

const (
	PhaseRequest  Phase = "request"
	PhaseResponse Phase = "response"
	PhaseBoth     Phase = "both"
)

func (p Phase) covers(target Phase) bool { return p == PhaseBoth || p == target }

const (
	// FailOpen skips a detector that fails and counts the failure.
	FailOpen = "open"
	// FailClosed blocks when a detector fails.
	FailClosed = "closed"
)

// Policy is one configured policy.
type Policy struct {
	Name   string
	Phase  Phase
	Action Action
	// FailMode is FailOpen (also when empty) or FailClosed.
	FailMode string
	// Model is a pattern in which '*' matches any text, including '/'. An empty
	// pattern matches every model.
	Model     string
	Detectors []DetectorSpec
}

// DetectorSpec configures one detector of a policy. Fields that the named
// detector does not use are ignored.
type DetectorSpec struct {
	Name      string   // pii, secrets, prompt_injection, content, webhook or llm_judge
	Types     []string // pii, secrets: what to look for; empty means the defaults
	Terms     []string // content: words and phrases, matched without regard to case
	Threshold float64  // prompt_injection: score from which text is reported; 0 means 0.5
	URL       string   // webhook: address of the classifier
	TimeoutMs int      // webhook, llm_judge: time limit of one call; 0 means 5 seconds
	Model     string   // llm_judge: provider/model
	Prompt    string   // llm_judge: what counts as a violation
}

// Content is one text to inspect. JSON marks a value such as the arguments of a
// tool call: it is inspected as compact JSON, and must still be a JSON object
// after redaction.
type Content struct {
	Text string
	JSON bool
}

// Finding says where a detector of a policy found something. Start and End are
// byte offsets into the text with the index Text; for JSON content they refer to
// the compact form. The matched text is deliberately not part of a finding.
type Finding struct {
	Policy     string
	Detector   string
	Type       string
	Text       int
	Start, End int
}

// Failure is a detector that could not do its work.
type Failure struct {
	Policy   string
	Detector string
	Reason   string
}

// maxFindings bounds the findings that a verdict lists.
const maxFindings = 100

// Verdict is the outcome of an evaluation.
type Verdict struct {
	// Action is the strongest action that was taken; empty when nothing was found.
	Action Action
	// Texts holds the contents after redaction, in the order they were given. It
	// is set only when Action is ActionRedact.
	Texts []string
	// Findings lists the first findings, in the order of the text, and FindingCount
	// counts all of them.
	Findings     []Finding
	FindingCount int
	Failures     []Failure
}

// Blocked reports whether the content must not be passed on.
func (v Verdict) Blocked() bool { return v.Action == ActionBlock }

// add takes over what was found at offset in a longer text.
func (v *Verdict) add(part Verdict, offset int) {
	if part.Action.strength() > v.Action.strength() {
		v.Action = part.Action
	}
	for _, f := range part.Findings[:min(len(part.Findings), maxFindings-len(v.Findings))] {
		f.Start += offset
		f.End += offset
		v.Findings = append(v.Findings, f)
	}
	v.FindingCount += part.FindingCount
	v.Failures = append(v.Failures, part.Failures...)
}

// LogValue describes the verdict without any inspected text.
func (v Verdict) LogValue() slog.Value {
	findings := make([]string, len(v.Findings))
	for i, f := range v.Findings {
		findings[i] = fmt.Sprintf("%s: %s.%s in text %d at %d-%d", f.Policy, f.Detector, f.Type, f.Text, f.Start, f.End)
	}
	failures := make([]string, len(v.Failures))
	for i, f := range v.Failures {
		failures[i] = fmt.Sprintf("%s: %s: %s", f.Policy, f.Detector, f.Reason)
	}
	return slog.GroupValue(
		slog.String("action", string(v.Action)),
		slog.Int("finding_count", v.FindingCount),
		slog.Any("findings", findings),
		slog.Any("failures", failures),
	)
}

// MetricsSink receives the package's metrics.
type MetricsSink interface {
	// IncGuardrailEvaluation counts one finding, or one failure when action is
	// "error".
	IncGuardrailEvaluation(detector, action, phase string)
	// ObserveGuardrailLatency records the time that one evaluation, or all
	// evaluations of one stream together, took.
	ObserveGuardrailLatency(seconds float64)
}

type noMetrics struct{}

func (noMetrics) IncGuardrailEvaluation(string, string, string) {}
func (noMetrics) ObserveGuardrailLatency(float64)               {}
