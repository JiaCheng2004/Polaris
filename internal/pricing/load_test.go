package pricing

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePrices(t *testing.T, path, models string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("version: 1\nmodels:\n"+models), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBundledPricesHaveASource(t *testing.T) {
	entries, err := readBundled()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("there are no bundled prices")
	}
	for key, entry := range entries {
		if !strings.HasPrefix(entry.Source, "https://") || entry.EffectiveFrom == "" {
			t.Errorf("%s does not say where (%q) and when (%q) its prices were read", key, entry.Source, entry.EffectiveFrom)
		}
		if entry.BillingUnit() == "unknown" {
			t.Errorf("%s has no unit", key)
		}
	}
}

func TestLoadPutsTheOperatorsPricesFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prices.yaml")
	var bundledModel string
	for key, entry := range bundled() {
		if !strings.HasSuffix(key, "*") && len(entry.Pricing) > 1 {
			bundledModel = key
			break
		}
	}
	writePrices(t, path, "  "+bundledModel+": {pricing: {per_call: 5}}\n  own/model: {pricing: {input_per_mtok: 0}}\n  ollama/*: {pricing: {per_call: 1}}\n")
	catalog, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if entry, ok := catalog.Lookup(bundledModel); !ok || len(entry.Pricing) != 1 || entry.Pricing[PerCall] != 5 || entry.Source != "" {
		t.Errorf("%s = %+v, want only what the file says", bundledModel, entry)
	}
	if entry, ok := catalog.Lookup("own/model"); !ok || !maps.Equal(entry.Pricing, Rates{InputPerMTok: 0}) {
		t.Errorf("own/model = %+v, %t", entry, ok)
	}
	if entry, _ := catalog.Lookup("ollama/anything"); entry.Pricing[PerCall] != 1 {
		t.Errorf("ollama/anything = %+v", entry)
	}
	if got, want := len(catalog.models)+len(catalog.prefixes), len(bundled())+1; got != want {
		t.Errorf("the catalog has %d entries, want %d", got, want)
	}
	if entry, _ := Default().Lookup(bundledModel); entry.Pricing[PerCall] == 5 {
		t.Error("loading a file changed the bundled prices")
	}
}

func TestLoadWithoutAFile(t *testing.T) {
	if catalog, err := Load(""); err != nil || catalog != Default() {
		t.Errorf("Load(\"\") = %p, %v", catalog, err)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil || !strings.Contains(err.Error(), "missing.yaml") {
		t.Errorf("a missing file gives %v", err)
	}
}

func TestLoadRefusesMistakes(t *testing.T) {
	model := func(entry string) string { return "version: 1\nmodels:\n  own/model: {" + entry + "}\n" }
	for name, test := range map[string]struct{ text, message string }{
		"nothing":            {"", "version must be 1"},
		"no YAML":            {"{", "did not find"},
		"another version":    {"version: 2\nmodels: {own/model: {pricing: {per_call: 1}}}", "version must be 1"},
		"no models":          {"version: 1", "models must not be empty"},
		"unknown field":      {"version: 1\nmodel: {}", "field model not found"},
		"second document":    {model("pricing: {per_call: 1}") + "---\nversion: 1\n", "single YAML document"},
		"broken end":         {model("pricing: {per_call: 1}") + "---\n{", "single YAML document"},
		"no provider":        {"version: 1\nmodels: {model: {pricing: {per_call: 1}}}", `"model" must be provider/model`},
		"no name":            {"version: 1\nmodels: {own/: {pricing: {per_call: 1}}}", `"own/" must be provider/model`},
		"star in the middle": {"version: 1\nmodels: {own/a*b: {pricing: {per_call: 1}}}", `"own/a*b" must be provider/model`},
		"star as provider":   {"version: 1\nmodels: {'*': {pricing: {per_call: 1}}}", `"*" must be provider/model`},
		"space":              {"version: 1\nmodels: {'own/model ': {pricing: {per_call: 1}}}", `"own/model " must be provider/model`},

		"twice":                 {model("pricing: {per_call: 1, per_call: 2}"), "already defined"},
		"unknown entry field":   {model("prices: {per_call: 1}"), "field prices not found"},
		"no prices":             {model("notes: free"), "models.own/model: pricing: must name at least one rate"},
		"empty prices":          {model("pricing: {}"), "pricing: must name at least one rate"},
		"unknown rate":          {model("pricing: {input_per_token: 1}"), `pricing: "input_per_token" is not a known rate`},
		"rate as text":          {model("pricing: {per_call: '1'}"), "cannot unmarshal"},
		"negative rate":         {model("pricing: {per_call: -1}"), "per_call must be a finite number that is not negative"},
		"no number":             {model("pricing: {per_call: .nan}"), "per_call must be a finite number"},
		"endless rate":          {model("pricing: {per_call: .inf}"), "per_call must be a finite number"},
		"multiplier alone":      {model("pricing: {multiplier: 2}"), `"multiplier" is not a known rate`},
		"both kinds":            {model("pricing: {per_call: 1}, tiered_pricing: [{range: [0, 0], per_call: 1}]"), "exclude each other"},
		"no bands":              {model("tiered_pricing: []"), "tiered_pricing must not be empty"},
		"bands begin late":      {model("tiered_pricing: [{range: [1, 0], per_call: 1}]"), "tiered_pricing[0].range must begin at 0"},
		"gap between bands":     {model("tiered_pricing: [{range: [0, 10], per_call: 1}, {range: [11, 0], per_call: 1}]"), "tiered_pricing[1].range must begin at 10"},
		"band after the last":   {model("tiered_pricing: [{range: [0, 0], per_call: 1}, {range: [0, 5], per_call: 1}]"), "tiered_pricing[0].range must end above 0"},
		"band ends too early":   {model("tiered_pricing: [{range: [0, 10], per_call: 1}, {range: [10, 10], per_call: 1}]"), "tiered_pricing[1].range must end above 10"},
		"negative band":         {model("tiered_pricing: [{range: [0, -1], per_call: 1}]"), "tiered_pricing[0].range must end above 0"},
		"band without rates":    {model("tiered_pricing: [{range: [0, 0]}]"), "tiered_pricing[0]: must name at least one rate"},
		"unknown rate in band":  {model("tiered_pricing: [{range: [0, 0], multiplier: 1}]"), `tiered_pricing[0]: "multiplier" is not a known rate`},
		"unknown tier":          {model("pricing: {per_call: 1}, tiers: {slow: {per_call: 1}}"), `tiers: "slow" must be one of batch, flex, priority, standard`},
		"empty tier":            {model("pricing: {per_call: 1}, tiers: {flex: {}}"), "tiers.flex: must name at least one rate"},
		"bad rate of a tier":    {model("pricing: {per_call: 1}, tiers: {flex: {multiplier: 1, per_call: -1}}"), "tiers.flex: per_call must be a finite number"},
		"negative multiplier":   {model("pricing: {per_call: 1}, tiers: {flex: {multiplier: -1}}"), "tiers.flex: multiplier must be a finite number"},
		"name of a deployment":  {model("pricing: {per_call: 1}, deployments: {'two words': {multiplier: 1}}"), `deployments: "two words" must be at most 128 letters`},
		"slash at the front":    {model("pricing: {per_call: 1}, deployments: {/us: {multiplier: 1}}"), `deployments: "/us" must be at most 128 letters`},
		"long deployment name":  {model("pricing: {per_call: 1}, deployments: {" + strings.Repeat("a", 129) + ": {multiplier: 1}}"), "must be at most 128 letters"},
		"unknown resolution":    {model("pricing: {per_call: 1}, resolutions: {4K: {multiplier: 1}}"), `resolutions: "4K" must be a resolution in lower case`},
		"rate of a resolution":  {model("pricing: {per_call: 1}, resolutions: {4k: {price: 1}}"), `resolutions.4k: "price" is not a known rate`},
		"rate of a deployment":  {model("pricing: {per_call: 1}, deployments: {us: {price: 1}}"), `deployments.us: "price" is not a known rate`},
		"another currency":      {model("pricing: {per_call: 1}, currency: EUR"), `currency "EUR" is not supported`},
		"no date":               {model("pricing: {per_call: 1}, effective_from: July"), `not "July"`},
		"ends before it begins": {model("pricing: {per_call: 1}, effective_from: '2026-07-02', effective_until: '2026-07-01'"), "effective_until must not be before effective_from"},
		"billing mode":          {model("pricing: {per_call: 1}, billing_mode: often"), `billing_mode "often" is invalid`},
		"daily limit":           {model("pricing: {per_call: 1}, daily_limit: -1"), "daily_limit must be a finite number"},
		"concurrency limit":     {model("pricing: {per_call: 1}, concurrency_limit: -1"), "concurrency_limit must not be negative"},
		"additional unit":       {model("pricing: {per_call: 1}, additional_units: {search: -1}"), "additional_units: search must be a finite number"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "prices.yaml")
			if err := os.WriteFile(path, []byte(test.text), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if err == nil {
				t.Fatal("the file was accepted")
			}
			if text := err.Error(); !strings.Contains(text, test.message) || !strings.Contains(text, path) {
				t.Errorf("error = %q, want %q and the path", text, test.message)
			}
		})
	}
}

func TestLoadAcceptsEverythingThatIsDocumented(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prices.yaml")
	writePrices(t, path, `  own/model:
    source: https://example.com/prices
    effective_from: 2026-07-01
    effective_until: 2026-07-01
    currency: usd
    notes: Contract of July.
    billing_mode: usage_based
    unit: token
    quota_bucket: shared
    daily_limit: 0
    concurrency_limit: 0
    tiered_pricing:
      - {id: short, range: [0, 1000], input_per_mtok: 1, output_per_mtok: 0}
      - {range: [1000, 5000], input_per_mtok: 2, output_per_mtok: 0}
    tiers:
      batch: {multiplier: 0}
      priority: {multiplier: 2, input_per_mtok: 9}
    deployments:
      us-east/priority:v2: {input_per_mtok: 3}
    resolutions: {1080p: {multiplier: 1.5}, 4k: {output_per_video_second: 1, output_per_video_second_with_audio: 2}}
    additional_units: {web_search_per_1k_calls: 10}
  own/family/*: {pricing: {input_per_mtok: 1}}
`)
	catalog, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := catalog.Lookup("own/model")
	if len(entry.TieredPricing) != 2 || entry.TieredPricing[1].Range != [2]int{1000, 5000} || entry.TieredPricing[1].Rates[InputPerMTok] != 2 ||
		entry.Tiers["priority"][Multiplier] != 2 || entry.AdditionalUnits["web_search_per_1k_calls"] != 10 || *entry.DailyLimit != 0 {
		t.Errorf("entry = %+v", entry)
	}
	if _, ok := catalog.Lookup("own/family/large"); !ok {
		t.Error("a prefix with a slash does not match")
	}
}

func TestBillingUnit(t *testing.T) {
	for want, entry := range map[string]Entry{
		"token":     {Pricing: Rates{OutputPerImage: 1, OutputImageTokenPerMTok: 1}},
		"second":    {TieredPricing: []Band{{Rates: Rates{InputPerCharacter: 1, InputPerAudioSecond: 1}}}},
		"character": {Pricing: Rates{InputPerCharacter: 0}},
		"image":     {Pricing: Rates{OutputPerImage: 1}},
		"call":      {Pricing: Rates{OutputPerImage: 1}, Deployments: map[string]Rates{"us": {PerCall: 1}}},
		"page":      {Unit: "page", Pricing: Rates{PerCall: 1}},
		"unknown":   {},
	} {
		if got := entry.BillingUnit(); got != want {
			t.Errorf("unit of %+v = %s, want %s", entry, got, want)
		}
	}
}

func TestChargesLooksEverywhere(t *testing.T) {
	entry := Entry{
		TieredPricing: []Band{{Rates: Rates{InputPerMTok: 1}}, {Rates: Rates{OutputPerMTok: 1}}},
		Resolutions:   map[string]Rates{"4k": {OutputPerVideoSecond: 1}},
		Tiers:         map[string]Rates{"flex": {OutputPerImage: 1}},
		Deployments:   map[string]Rates{"us": {PerCall: 1}},
	}
	for _, rate := range []string{InputPerMTok, OutputPerMTok, OutputPerVideoSecond, OutputPerImage, PerCall} {
		if !entry.Charges(rate) {
			t.Errorf("%s was not found", rate)
		}
	}
	if entry.Charges(InputPerCharacter) || (Entry{Pricing: Rates{PerCall: 1, InputPerMTok: 0}}).Charges(InputPerMTok) {
		t.Error("a rate was found that costs nothing")
	}
}
