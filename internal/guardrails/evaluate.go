package guardrails

import (
	"context"
	"slices"
	"strings"
	"time"
)

// Evaluate applies the selected policies to complete texts, all of which belong to
// the same request or response. Remote detectors get all of them in one call.
func (s *Selection) Evaluate(ctx context.Context, contents []Content) Verdict {
	if s == nil || !slices.ContainsFunc(contents, func(c Content) bool { return strings.TrimSpace(c.Text) != "" }) {
		return Verdict{}
	}
	defer s.set.observeLatency(time.Now())

	texts := make([]inspected, len(contents))
	for i, content := range contents {
		texts[i] = prepare(content)
	}
	result := outcome{selection: s}
	for i, text := range texts {
		hits := text.scan(s.policies, 0, false)
		for j := range hits {
			hits[j].text = i
		}
		result.add(hits...)
	}
	result.askRemote(ctx, texts)
	sortHits(result.hits)
	if result.action == ActionRedact {
		result.redact(texts, contents)
	}
	return result.verdict()
}

func (s *Set) observeLatency(start time.Time) {
	s.metrics.ObserveGuardrailLatency(time.Since(start).Seconds())
}

// outcome collects what the detectors of a selection report.
type outcome struct {
	selection *Selection
	action    Action
	hits      []hit
	failures  []Failure
	texts     []string
}

func (o *outcome) add(hits ...hit) {
	o.hits = append(o.hits, hits...)
	for _, h := range hits {
		action := h.rule.policy.action
		o.raise(action)
		o.selection.set.metrics.IncGuardrailEvaluation(h.rule.detector, string(action), string(o.selection.phase))
	}
}

func (o *outcome) raise(action Action) {
	if action.strength() > o.action.strength() {
		o.action = action
	}
}

// fail records a detector that could not inspect the content.
func (o *outcome) fail(p *policy, detector, reason string) {
	o.failures = append(o.failures, Failure{Policy: p.name, Detector: detector, Reason: reason})
	o.selection.set.metrics.IncGuardrailEvaluation(detector, "error", string(o.selection.phase))
	if p.failClosed {
		o.raise(ActionBlock)
	}
}

// refuse blocks content in which the match of a rule cannot be masked.
func (o *outcome) refuse(by *rule, reason string) {
	o.fail(by.policy, by.detector, reason)
	o.action, o.texts = ActionBlock, nil
}

// askRemote runs the remote detectors until the content is blocked. Nothing that
// the others could find would change that.
func (o *outcome) askRemote(ctx context.Context, texts []inspected) {
	sent := make([]string, len(texts))
	for i, text := range texts {
		sent[i] = text.text
	}
	for _, p := range o.selection.policies {
		for _, d := range p.remote {
			if o.action == ActionBlock {
				return
			}
			findings, err := d.ask(ctx, sent)
			if err != nil {
				o.fail(p, d.name, failureReason(err))
				continue
			}
			for _, f := range findings {
				if f.start == f.end { // no position: the whole text
					f.start, f.end = 0, len(sent[f.text])
				}
				reporter := &rule{policy: p, detector: d.name, typ: remoteType(f.typ)}
				o.add(hit{rule: reporter, text: f.text, start: f.start, end: f.end})
			}
		}
	}
}

// masked returns the hits of redacting policies. What only observing policies found
// stays as it is.
func masked(hits []hit) []hit {
	return slices.DeleteFunc(slices.Clone(hits), func(h hit) bool { return h.rule.policy.action != ActionRedact })
}

func (o *outcome) redact(texts []inspected, contents []Content) {
	hits := masked(o.hits)
	o.texts = make([]string, len(contents))
	for i, content := range contents {
		own := 0
		for own < len(hits) && hits[own].text == i {
			own++
		}
		if own == 0 {
			o.texts[i] = content.Text
			continue
		}
		o.texts[i] = redact(texts[i].text, 0, hits[:own])
		if content.JSON && !isObject(o.texts[i]) {
			o.refuse(hits[0].rule, "redaction would leave invalid JSON")
			return
		}
		hits = hits[own:]
	}
}

func (o *outcome) verdict() Verdict {
	v := Verdict{Action: o.action, Texts: o.texts, Failures: o.failures, FindingCount: len(o.hits)}
	for _, h := range o.hits[:min(len(o.hits), maxFindings)] {
		v.Findings = append(v.Findings, Finding{
			Policy: h.rule.policy.name, Detector: h.rule.detector, Type: h.rule.typ,
			Text: h.text, Start: h.start, End: h.end,
		})
	}
	return v
}
