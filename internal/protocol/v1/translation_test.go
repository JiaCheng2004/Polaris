package v1

import "testing"

func TestTranslationPlanAccepted(t *testing.T) {
	t.Parallel()

	accepts := func(codes ...string) LossPolicy {
		return LossPolicy{Mode: LossPolicyAllowListed, AcceptedCodes: codes}
	}
	lossy := TranslationPlan{Losses: []ProjectionLoss{{Code: "one"}, {Code: "two"}}}
	rejected := TranslationPlan{Rejected: []UnsupportedFeature{{Code: "one"}}}
	for name, test := range map[string]struct {
		plan   TranslationPlan
		policy LossPolicy
		want   bool
	}{
		"nothing is lost":        {TranslationPlan{}, LossPolicy{}, true},
		"no policy":              {lossy, LossPolicy{}, false},
		"strict policy":          {lossy, LossPolicy{Mode: LossPolicyError, AcceptedCodes: []string{"one", "two"}}, false},
		"one loss not accepted":  {lossy, accepts("one", "three"), false},
		"all losses accepted":    {lossy, accepts("two", "one"), true},
		"rejected, not accepted": {rejected, accepts("one"), false},
	} {
		if got := test.plan.Accepted(test.policy); got != test.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}
