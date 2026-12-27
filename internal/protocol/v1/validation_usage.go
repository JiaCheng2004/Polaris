package v1

import (
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strings"
)

func (r UsageReport) Validate() error {
	v := &validator{}
	r.validate(v, "usage")
	return v.err()
}

func (r UsageReport) validate(v *validator, path string) {
	if r.Completeness != UsageCompletenessComplete && r.Completeness != UsageCompletenessPartial && r.Completeness != UsageCompletenessUnknown {
		v.add(path+".completeness", "invalid_enum", "unknown usage completeness")
	}
	if r.Completeness != UsageCompletenessComplete && len(r.Missing) == 0 {
		v.add(path+".missing", "required", "partial or unknown usage must identify missing dimensions")
	}
	if r.Completeness == UsageCompletenessComplete && len(r.Missing) > 0 {
		v.add(path+".missing", "conflict", "complete usage cannot contain missing dimensions")
	}
	validateUniqueStrings(v, path+".missing", r.Missing)
	distinct := v.distinct("usage dimensions with the same identity must be aggregated")
	for recordPath, record := range each(v, path+".records", r.Records) {
		record.validate(v, recordPath)
		distinct(recordPath, usageRecordKey(*record))
	}
	if len(r.ProviderRaw) > 0 {
		validateJSON(v, path+".provider_raw", r.ProviderRaw)
	}
}

func (r UsageRecord) validate(v *validator, path string) {
	if strings.TrimSpace(r.Dimension) == "" {
		v.add(path+".dimension", "required", "must not be empty")
	}
	if !decimalPattern.MatchString(r.Quantity) {
		v.add(path+".quantity", "invalid_decimal", "must be a non-negative decimal without exponent notation")
	}
	if !validUsageUnit(r.Unit) {
		v.add(path+".unit", "invalid_enum", "unknown usage unit")
	}
	if r.Source != UsageSourceProviderReported && r.Source != UsageSourceMeasured && r.Source != UsageSourceEstimated {
		v.add(path+".source", "invalid_enum", "unknown usage source")
	}
}

func (r CostReport) Validate() error {
	v := &validator{}
	r.validate(v, "cost")
	return v.err()
}

func (r CostReport) validate(v *validator, path string) {
	if !currencyPattern.MatchString(r.Currency) {
		v.add(path+".currency", "invalid_currency", "must be a three-letter uppercase currency code")
	}
	if r.Completeness != CostCompletenessComplete && r.Completeness != CostCompletenessPartial && r.Completeness != CostCompletenessUnknown {
		v.add(path+".completeness", "invalid_enum", "unknown cost completeness")
	}
	if r.Completeness == CostCompletenessComplete && r.Total == "" {
		v.add(path+".total", "required", "complete cost requires a total")
	}
	if r.Total != "" && !decimalPattern.MatchString(r.Total) {
		v.add(path+".total", "invalid_decimal", "must be a non-negative decimal without exponent notation")
	}
	if r.Completeness != CostCompletenessComplete && len(r.Missing) == 0 {
		v.add(path+".missing", "required", "partial or unknown cost must identify missing dimensions")
	}
	if r.Completeness == CostCompletenessComplete && len(r.Missing) > 0 {
		v.add(path+".missing", "conflict", "complete cost cannot contain missing dimensions")
	}
	validateUniqueStrings(v, path+".missing", r.Missing)
	sum, valid := "0", true
	for linePath, line := range each(v, path+".line_items", r.LineItems) {
		line.validate(v, linePath)
		next, err := addDecimal(sum, line.Amount)
		sum, valid = next, valid && err == nil
	}
	if r.Total != "" && valid && len(r.LineItems) > 0 {
		total, err := canonicalDecimal(r.Total)
		if err == nil && total != sum {
			v.add(path+".total", "sum_mismatch", "must equal the sum of line item amounts")
		}
	}
}

func (i CostLineItem) validate(v *validator, path string) {
	if strings.TrimSpace(i.Dimension) == "" {
		v.add(path+".dimension", "required", "must not be empty")
	}
	for _, field := range []struct {
		name  string
		value string
	}{{"quantity", i.Quantity}, {"rate", i.Rate}, {"amount", i.Amount}} {
		if !decimalPattern.MatchString(field.value) {
			v.add(path+"."+field.name, "invalid_decimal", "must be a non-negative decimal without exponent notation")
		}
	}
	if strings.TrimSpace(i.Unit) == "" {
		v.add(path+".unit", "required", "must not be empty")
	}
	if strings.TrimSpace(i.RateUnit) == "" {
		v.add(path+".rate_unit", "required", "must not be empty")
	}
	if strings.TrimSpace(i.RateCardID) == "" {
		v.add(path+".rate_card_id", "required", "must not be empty")
	}
}

func MergeUsage(base, delta UsageReport) (UsageReport, error) {
	if err := base.Validate(); err != nil {
		return UsageReport{}, fmt.Errorf("base usage: %w", err)
	}
	if err := delta.Validate(); err != nil {
		return UsageReport{}, fmt.Errorf("delta usage: %w", err)
	}
	result := UsageReport{
		Records:      append([]UsageRecord(nil), base.Records...),
		Completeness: mergeUsageCompleteness(base.Completeness, delta.Completeness),
		Missing:      mergeStrings(base.Missing, delta.Missing),
		ProviderRaw:  append(json.RawMessage(nil), base.ProviderRaw...),
	}
	indexes := make(map[string]int, len(result.Records))
	for index, record := range result.Records {
		indexes[usageRecordKey(record)] = index
	}
	for _, record := range delta.Records {
		key := usageRecordKey(record)
		if index, exists := indexes[key]; exists {
			quantity, err := addDecimal(result.Records[index].Quantity, record.Quantity)
			if err != nil {
				return UsageReport{}, fmt.Errorf("merge usage %s: %w", key, err)
			}
			result.Records[index].Quantity = quantity
			continue
		}
		indexes[key] = len(result.Records)
		result.Records = append(result.Records, record)
	}
	if len(delta.ProviderRaw) > 0 {
		result.ProviderRaw = append(json.RawMessage(nil), delta.ProviderRaw...)
	}
	if result.Completeness == UsageCompletenessComplete {
		result.Missing = nil
	}
	if err := result.Validate(); err != nil {
		return UsageReport{}, err
	}
	return result, nil
}

func usageRecordKey(record UsageRecord) string {
	return strings.Join([]string{
		record.Dimension,
		string(record.Unit),
		record.Scope,
		fmt.Sprintf("%t", record.Billable),
		string(record.Source),
		record.Provider,
		record.Model,
		record.ServiceTier,
	}, "\x00")
}

func validUsageUnit(unit UsageUnit) bool {
	switch unit {
	case UsageUnitToken, UsageUnitSecond, UsageUnitImage, UsageUnitPixel,
		UsageUnitByte, UsageUnitByteHour, UsageUnitCall, UsageUnitRequest, UsageUnitCharacter:
		return true
	default:
		return false
	}
}

func mergeUsageCompleteness(left, right UsageCompleteness) UsageCompleteness {
	if left == UsageCompletenessUnknown || right == UsageCompletenessUnknown {
		return UsageCompletenessUnknown
	}
	if left == UsageCompletenessPartial || right == UsageCompletenessPartial {
		return UsageCompletenessPartial
	}
	return UsageCompletenessComplete
}

func mergeStrings(left, right []string) []string {
	merged := slices.Concat(left, right)
	slices.Sort(merged)
	return slices.Compact(merged)
}

func addDecimal(left, right string) (string, error) {
	l, err := parseDecimal(left)
	if err != nil {
		return "", err
	}
	r, err := parseDecimal(right)
	if err != nil {
		return "", err
	}
	scale := max(r.scale, l.scale)
	lvalue := new(big.Int).Set(l.value)
	rvalue := new(big.Int).Set(r.value)
	lvalue.Mul(lvalue, pow10(scale-l.scale))
	rvalue.Mul(rvalue, pow10(scale-r.scale))
	lvalue.Add(lvalue, rvalue)
	return formatDecimal(lvalue, scale), nil
}

func canonicalDecimal(value string) (string, error) {
	parsed, err := parseDecimal(value)
	if err != nil {
		return "", err
	}
	return formatDecimal(parsed.value, parsed.scale), nil
}

type parsedDecimal struct {
	value *big.Int
	scale int
}

func parseDecimal(value string) (parsedDecimal, error) {
	if !decimalPattern.MatchString(value) {
		return parsedDecimal{}, fmt.Errorf("invalid non-negative decimal %q", value)
	}
	parts := strings.SplitN(value, ".", 2)
	scale := 0
	digits := parts[0]
	if len(parts) == 2 {
		scale = len(parts[1])
		digits += parts[1]
	}
	integer := new(big.Int)
	if _, ok := integer.SetString(digits, 10); !ok {
		return parsedDecimal{}, fmt.Errorf("invalid decimal %q", value)
	}
	return parsedDecimal{value: integer, scale: scale}, nil
}

func formatDecimal(value *big.Int, scale int) string {
	digits := value.String()
	if scale == 0 {
		return digits
	}
	if len(digits) <= scale {
		digits = strings.Repeat("0", scale-len(digits)+1) + digits
	}
	point := len(digits) - scale
	formatted := digits[:point] + "." + digits[point:]
	formatted = strings.TrimRight(formatted, "0")
	formatted = strings.TrimRight(formatted, ".")
	if formatted == "" {
		return "0"
	}
	return formatted
}

func pow10(power int) *big.Int {
	if power <= 0 {
		return big.NewInt(1)
	}
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(power)), nil)
}
