package v1

import (
	"testing"
)

func TestMergeUsageUsesExactDecimals(t *testing.T) {
	t.Parallel()

	base := UsageReport{
		Completeness: UsageCompletenessComplete,
		Records: []UsageRecord{{
			Dimension: UsageDimensionInputTextTokens, Quantity: "9007199254740993.1", Unit: UsageUnitToken,
			Billable: true, Source: UsageSourceProviderReported, Provider: "openai", Model: "gpt-test",
		}},
	}
	delta := UsageReport{
		Completeness: UsageCompletenessComplete,
		Records: []UsageRecord{{
			Dimension: UsageDimensionInputTextTokens, Quantity: "0.9", Unit: UsageUnitToken,
			Billable: true, Source: UsageSourceProviderReported, Provider: "openai", Model: "gpt-test",
		}},
	}
	merged, err := MergeUsage(base, delta)
	if err != nil {
		t.Fatalf("MergeUsage() error = %v", err)
	}
	if got, want := merged.Records[0].Quantity, "9007199254740994"; got != want {
		t.Fatalf("quantity = %q, want %q", got, want)
	}
}

func TestMergeUsagePreservesDistinctProvenance(t *testing.T) {
	t.Parallel()

	base := UsageReport{Completeness: UsageCompletenessComplete, Records: []UsageRecord{{
		Dimension: UsageDimensionOutputTextTokens, Quantity: "2", Unit: UsageUnitToken,
		Source: UsageSourceProviderReported,
	}}}
	delta := UsageReport{Completeness: UsageCompletenessPartial, Missing: []string{"tokens.reasoning"}, Records: []UsageRecord{{
		Dimension: UsageDimensionOutputTextTokens, Quantity: "3", Unit: UsageUnitToken,
		Source: UsageSourceEstimated,
	}}}
	merged, err := MergeUsage(base, delta)
	if err != nil {
		t.Fatalf("MergeUsage() error = %v", err)
	}
	if len(merged.Records) != 2 {
		t.Fatalf("records = %d, want 2", len(merged.Records))
	}
	if merged.Completeness != UsageCompletenessPartial || len(merged.Missing) != 1 {
		t.Fatalf("completeness = %q missing = %v", merged.Completeness, merged.Missing)
	}
}

func TestUsageReportRejectsDuplicateIdentity(t *testing.T) {
	t.Parallel()

	record := UsageRecord{Dimension: UsageDimensionRequests, Quantity: "1", Unit: UsageUnitRequest, Source: UsageSourceMeasured}
	report := UsageReport{Completeness: UsageCompletenessComplete, Records: []UsageRecord{record, record}}
	if err := report.Validate(); !hasValidationCode(err, "duplicate") {
		t.Fatalf("Validate() error = %v, want duplicate", err)
	}
}

func TestCostReportChecksExactLineSum(t *testing.T) {
	t.Parallel()

	report := CostReport{
		Currency: "USD", Total: "0.3", Completeness: CostCompletenessComplete, RateCardID: "rates_1",
		LineItems: []CostLineItem{
			{Dimension: "input", Quantity: "1", Unit: "token", Rate: "0.1", RateUnit: "token", Amount: "0.1", RateCardID: "rates_1"},
			{Dimension: "output", Quantity: "1", Unit: "token", Rate: "0.2", RateUnit: "token", Amount: "0.2", RateCardID: "rates_1"},
		},
	}
	if err := report.Validate(); err != nil {
		t.Fatalf("Validate(valid) error = %v", err)
	}
	report.Total = "0.3000000000000001"
	if err := report.Validate(); !hasValidationCode(err, "sum_mismatch") {
		t.Fatalf("Validate(mismatch) error = %v, want sum_mismatch", err)
	}
}

func TestPartialUsageAndCostRequireMissingDimensions(t *testing.T) {
	t.Parallel()

	if err := (UsageReport{Completeness: UsageCompletenessPartial}).Validate(); !hasValidationCode(err, "required") {
		t.Fatalf("usage error = %v", err)
	}
	if err := (CostReport{Currency: "USD", Completeness: CostCompletenessUnknown}).Validate(); !hasValidationCode(err, "required") {
		t.Fatalf("cost error = %v", err)
	}
}
