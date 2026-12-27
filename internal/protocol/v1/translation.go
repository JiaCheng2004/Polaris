package v1

import "slices"

type LossPolicyMode string

const (
	LossPolicyError       LossPolicyMode = "error"
	LossPolicyAllowListed LossPolicyMode = "allow_listed"
)

type LossPolicy struct {
	Mode          LossPolicyMode `json:"mode,omitempty"`
	AcceptedCodes []string       `json:"accepted_codes,omitempty"`
}

type UnsupportedFeature struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ProjectionLoss struct {
	Path        string `json:"path"`
	Code        string `json:"code"`
	Message     string `json:"message"`
	Recoverable bool   `json:"recoverable,omitempty"`
}

// TranslationPlan says what a request loses when it is translated for a target. What is
// rejected cannot be translated at all.
type TranslationPlan struct {
	Source   string               `json:"source"`
	Target   string               `json:"target"`
	Rejected []UnsupportedFeature `json:"rejected,omitempty"`
	Losses   []ProjectionLoss     `json:"losses,omitempty"`
}

// Accepted reports whether the translation may go ahead under a valid policy. The caller
// can accept losses, but nothing that is rejected.
func (p TranslationPlan) Accepted(policy LossPolicy) bool {
	accepted := map[string]bool{}
	if policy.Mode == LossPolicyAllowListed {
		for _, code := range policy.AcceptedCodes {
			accepted[code] = true
		}
	}
	return len(p.Rejected) == 0 && !slices.ContainsFunc(p.Losses, func(loss ProjectionLoss) bool { return !accepted[loss.Code] })
}
