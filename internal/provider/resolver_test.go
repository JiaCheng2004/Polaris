package provider

import (
	"errors"
	"slices"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// variants configures one model family with two providers, and another model.
// The catalog ranks the OpenAI variant first.
func variants() map[string]config.ProviderConfig {
	chat := func(capabilities ...modality.Capability) config.ModelConfig {
		return config.ModelConfig{Modality: modality.ModalityChat, Capabilities: capabilities}
	}
	return map[string]config.ProviderConfig{
		"openai": {APIKey: "key", Models: map[string]config.ModelConfig{
			"gpt-6-luna":             chat(modality.CapabilityStreaming, modality.CapabilityFunctionCalling),
			"text-embedding-3-small": {Modality: modality.ModalityEmbed},
		}},
		"openrouter": {APIKey: "key", Models: map[string]config.ModelConfig{
			"openai/gpt-6-luna": chat(modality.CapabilityStreaming, modality.CapabilityFunctionCalling, modality.CapabilityVision),
		}},
		"deepseek": {APIKey: "key", Models: map[string]config.ModelConfig{
			"deepseek-chat": chat(modality.CapabilityStreaming),
		}},
	}
}

func TestResolve(t *testing.T) {
	const (
		direct   = "openai/gpt-6-luna"
		resold   = "openrouter/openai/gpt-6-luna"
		deepSeek = "deepseek/deepseek-chat"
	)
	registry, warnings := newRegistry(t, variants(), config.RoutingConfig{
		Aliases: map[string]string{
			"default-chat":  direct,
			"DeepSeek Chat": direct, // also the catalog's name for another model
		},
		Selectors: map[string]config.RoutingSelector{
			"tools":         {Modality: modality.ModalityChat, Capabilities: []modality.Capability{modality.CapabilityFunctionCalling}},
			"any-chat":      {Modality: modality.ModalityChat, Providers: []string{"deepseek", " openrouter "}},
			"prefer-family": {Modality: modality.ModalityChat, Prefer: []string{"gpt-6-luna"}, ExcludeProviders: []string{"openai"}},
			"prefer-model":  {Modality: modality.ModalityChat, Prefer: []string{resold}},
			"GPT-6 Luna":    {Modality: modality.ModalityChat, Providers: []string{"deepseek"}}, // also a catalog name
		},
	})
	if len(warnings) != 0 {
		t.Fatalf("warnings = %q, want none", warnings)
	}
	hint := func(set func(*modality.RoutingOptions)) *modality.RoutingOptions {
		options := &modality.RoutingOptions{}
		set(options)
		return options
	}
	only := func(providers ...string) *modality.RoutingOptions {
		return hint(func(o *modality.RoutingOptions) { o.Providers = providers })
	}
	vision := []modality.Capability{modality.CapabilityVision}

	for name, test := range map[string]struct {
		request      string
		kind         modality.Modality
		hints        *modality.RoutingOptions
		capabilities []modality.Capability
		want         string
		mode         string
		err          error
	}{
		"canonical ID":                        {request: resold, want: resold, mode: "exact"},
		"canonical ID ignores hints":          {request: direct, hints: only("openrouter"), want: direct, mode: "exact"},
		"canonical ID of another modality":    {request: direct, kind: modality.ModalityEmbed, err: ErrModalityMismatch},
		"canonical ID without the capability": {request: direct, capabilities: vision, err: ErrCapabilityMissing},
		"unknown canonical ID":                {request: "openai/none", err: ErrUnknownModel},
		"unknown name":                        {request: "none", err: ErrUnknownAlias},
		"empty name":                          {err: ErrUnknownAlias},

		"alias":                        {request: "default-chat", want: direct, mode: "alias"},
		"alias ignores hints":          {request: "default-chat", hints: only("openrouter"), want: direct, mode: "alias"},
		"alias without the capability": {request: "default-chat", capabilities: vision, err: ErrCapabilityMissing},
		"catalog alias":                {request: "text-embedding-3-small", want: "openai/text-embedding-3-small", mode: "family"},
		"operator renames an alias":    {request: "DeepSeek Chat", want: direct, mode: "alias"},
		"operator renames a family":    {request: "GPT-6 Luna", want: deepSeek, mode: "selector"},

		"family":                        {request: "gpt-6-luna", want: direct, mode: "family"},
		"family, required capability":   {request: "gpt-6-luna", capabilities: vision, want: resold, mode: "family"},
		"family, required modality":     {request: "gpt-6-luna", kind: modality.ModalityEmbed, err: ErrRouteNotResolved},
		"family, hinted provider":       {request: "gpt-6-luna", hints: only("openrouter"), want: resold, mode: "request_hint"},
		"family, provider order":        {request: "gpt-6-luna", hints: only("openrouter", "openai"), want: resold, mode: "request_hint"},
		"family, unknown provider":      {request: "gpt-6-luna", hints: only("nobody"), err: ErrRouteNotResolved},
		"family, excluded provider":     {request: "gpt-6-luna", hints: hint(func(o *modality.RoutingOptions) { o.ExcludeProviders = []string{" openai "} }), want: resold, mode: "request_hint"},
		"family, hinted capability":     {request: "gpt-6-luna", hints: hint(func(o *modality.RoutingOptions) { o.Capabilities = vision }), want: resold, mode: "request_hint"},
		"family, hinted preference":     {request: "gpt-6-luna", hints: hint(func(o *modality.RoutingOptions) { o.Prefer = []string{resold} }), want: resold, mode: "request_hint"},
		"family, preference outside it": {request: "gpt-6-luna", hints: hint(func(o *modality.RoutingOptions) { o.Prefer = []string{deepSeek} }), want: direct, mode: "request_hint"},
		"family, hints without content": {request: "gpt-6-luna", hints: &modality.RoutingOptions{}, want: direct, mode: "family"},

		"selector":                 {request: "tools", want: direct, mode: "selector"},
		"selector, provider order": {request: "any-chat", want: deepSeek, mode: "selector"},
		"selector, provider order and capability":  {request: "any-chat", capabilities: vision, want: resold, mode: "selector"},
		"selector, hinted provider":                {request: "any-chat", hints: only("openrouter"), want: resold, mode: "request_hint"},
		"selector, hinted provider order":          {request: "any-chat", hints: only("openrouter", "deepseek"), want: resold, mode: "request_hint"},
		"selector does not admit another provider": {request: "any-chat", hints: only("openai"), err: ErrRouteNotResolved},
		"selector prefers the admitted variant":    {request: "prefer-family", want: resold, mode: "selector"},
		"selector prefers a model":                 {request: "prefer-model", want: resold, mode: "selector"},
		"a hint takes precedence over it":          {request: "prefer-model", hints: hint(func(o *modality.RoutingOptions) { o.Prefer = []string{"default-chat"} }), want: direct, mode: "request_hint"},
		"preferring a selector has no effect":      {request: "any-chat", hints: hint(func(o *modality.RoutingOptions) { o.Prefer = []string{"prefer-model"} }), want: deepSeek, mode: "request_hint"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := registry.Resolve(test.request, test.kind, test.hints, test.capabilities...)
			if !errors.Is(err, test.err) || (err == nil) != (test.err == nil) {
				t.Fatalf("Resolve() = %s, %v, want error %v", got.Model.ID, err, test.err)
			}
			if got.Model.ID != test.want || got.Mode != test.mode {
				t.Fatalf("Resolve() = %s by %s, want %s by %s", got.Model.ID, got.Mode, test.want, test.mode)
			}
		})
	}
}

// A request can only choose among what the selector admits. Hints and selector
// that contradict must not admit every model.
func TestContradictingConstraintsAdmitNothing(t *testing.T) {
	registry, _ := newRegistry(t, variants(), config.RoutingConfig{Selectors: map[string]config.RoutingSelector{
		"strict": {
			Modality: modality.ModalityChat, Providers: []string{"openai"},
			Statuses: []string{"ga"}, VerificationClasses: []string{"strict"},
		},
	}})
	if id := resolve(t, registry, "strict").ID; id != "openai/gpt-6-luna" {
		t.Fatalf("selector resolved to %s", id)
	}
	for name, hints := range map[string]*modality.RoutingOptions{
		"provider":           {Providers: []string{"openrouter"}},
		"status":             {Statuses: []string{"preview"}},
		"verification class": {VerificationClasses: []string{"opt_in"}},
		"excluded provider":  {ExcludeProviders: []string{"openai"}},
		"capability":         {Capabilities: []modality.Capability{modality.CapabilityVision}},
	} {
		if got, err := registry.Resolve("strict", "", hints); !errors.Is(err, ErrRouteNotResolved) {
			t.Errorf("%s: Resolve() = %s, %v, want ErrRouteNotResolved", name, got.Model.ID, err)
		}
	}
}

func TestPolicyRanksModels(t *testing.T) {
	base := Model{ID: "p/m", Provider: "p", FamilyPriority: 10, VerificationClass: "opt_in", Status: "preview", CostTier: "balanced", LatencyTier: "balanced"}
	with := func(edit func(*Model)) *Model {
		model := base
		edit(&model)
		return &model
	}
	first := policy{providers: allowlist{"q", "p"}, costTier: "low", latencyTier: "fast"}
	for name, test := range map[string]struct{ better, worse *Model }{
		"provider order":            {with(func(m *Model) { m.Provider = "q" }), with(func(m *Model) { m.CostTier = "low" })},
		"wanted cost tier":          {with(func(m *Model) { m.CostTier = "low" }), with(func(m *Model) { m.LatencyTier = "fast" })},
		"other cost tier over none": {&base, with(func(m *Model) { m.CostTier = "" })},
		"wanted latency tier":       {with(func(m *Model) { m.LatencyTier = "fast" }), with(func(m *Model) { m.FamilyPriority = 1 })},
		"family priority":           {with(func(m *Model) { m.FamilyPriority = 1 }), with(func(m *Model) { m.VerificationClass = "strict" })},
		"verification":              {with(func(m *Model) { m.VerificationClass = "strict" }), with(func(m *Model) { m.Status = "ga" })},
		"unknown verification last": {with(func(m *Model) { m.VerificationClass = "skipped" }), with(func(m *Model) { m.VerificationClass = "" })},
		"status":                    {with(func(m *Model) { m.Status = "ga" }), with(func(m *Model) { m.ID = "a/a" })},
		"ID":                        {with(func(m *Model) { m.ID = "a/a" }), &base},
	} {
		if first.compare(test.better, test.worse) >= 0 || first.compare(test.worse, test.better) <= 0 {
			t.Errorf("%s does not decide", name)
		}
		for _, order := range [][]*Model{{test.better, test.worse}, {test.worse, test.better}} {
			if first.best(order) != test.better {
				t.Errorf("%s: the choice depends on the order of the candidates", name)
			}
		}
	}
}

func TestFallbacks(t *testing.T) {
	const (
		direct   = "openai/gpt-6-luna"
		resold   = "openrouter/openai/gpt-6-luna"
		deepSeek = "deepseek/deepseek-chat"
	)
	registry, _ := newRegistry(t, variants(), config.RoutingConfig{
		Aliases: map[string]string{"default-chat": direct},
		Selectors: map[string]config.RoutingSelector{
			"tools":         {Capabilities: []modality.Capability{modality.CapabilityFunctionCalling}, Prefer: []string{direct}},
			"no-deepseek":   {ExcludeProviders: []string{"deepseek"}, Prefer: []string{direct}, CostTier: "low"},
			"no-openrouter": {Providers: []string{"openai", "deepseek"}},
		},
		Fallbacks: []config.FallbackRule{
			{From: direct, To: []string{"xai/grok-4.7", resold}}, // xAI is not configured
			{From: "xai/grok-4.7", To: []string{direct}},
			{From: direct, To: []string{deepSeek}},
			{From: deepSeek, To: []string{"openai/text-embedding-3-small"}},
		},
	})
	for name, test := range map[string]struct {
		model  string
		hints  *modality.RoutingOptions
		needed []modality.Capability
		want   []string
	}{
		"in order":                   {model: direct, want: []string{resold, deepSeek}},
		"none":                       {model: resold},
		"of another modality":        {model: deepSeek},
		"with a capability":          {model: direct, needed: []modality.Capability{modality.CapabilityFunctionCalling}, want: []string{resold}},
		"of a selector":              {model: "tools", want: []string{resold}},
		"not of a provider":          {model: "no-deepseek", want: []string{resold}},
		"only of some providers":     {model: "no-openrouter", want: []string{deepSeek}},
		"without an excluded one":    {model: direct, hints: &modality.RoutingOptions{ExcludeProviders: []string{"openrouter"}}, want: []string{deepSeek}},
		"for an alias, without one":  {model: "default-chat", hints: &modality.RoutingOptions{ExcludeProviders: []string{"deepseek"}}, want: []string{resold}},
		"for a selector and hints":   {model: "tools", hints: &modality.RoutingOptions{ExcludeProviders: []string{"openrouter"}}},
		"with a wish, not a demand":  {model: direct, hints: &modality.RoutingOptions{CostTier: "premium", Prefer: []string{deepSeek}}, want: []string{resold, deepSeek}},
		"all others are ruled out":   {model: direct, hints: &modality.RoutingOptions{Providers: []string{"openai"}}},
		"with a demanded capability": {model: direct, hints: &modality.RoutingOptions{Capabilities: []modality.Capability{modality.CapabilityVision}}, want: []string{resold}},
	} {
		chosen, err := registry.Resolve(test.model, modality.ModalityChat, test.hints, test.needed...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := registry.Fallbacks(chosen); !slices.Equal(got, test.want) {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
}

// What the operator meant by a name does not change when the model behind it is
// unavailable, not even if the catalog has another use for the name.
func TestConfiguredNamesAreReserved(t *testing.T) {
	registry, warnings := newRegistry(t, variants(), config.RoutingConfig{
		Aliases:   map[string]string{"DeepSeek Chat": "anthropic/unavailable"},
		Selectors: map[string]config.RoutingSelector{"gpt-6-luna": {Modality: modality.ModalityVideo}},
	})
	if want := []string{
		"alias DeepSeek Chat points to unavailable model anthropic/unavailable",
		"selector gpt-6-luna did not match any enabled model and was skipped",
	}; !slices.Equal(warnings, want) {
		t.Errorf("warnings = %q, want %q", warnings, want)
	}
	for _, name := range []string{"DeepSeek Chat", "gpt-6-luna"} {
		if got, err := registry.Resolve(name, "", nil); !errors.Is(err, ErrUnknownAlias) {
			t.Errorf("Resolve(%s) = %s, %v, want ErrUnknownAlias", name, got.Model.ID, err)
		}
	}
	if routing := registry.RoutingMetadata(); len(routing.Aliases) != 0 || len(routing.Selectors) != 0 {
		t.Errorf("discovery lists names that lead nowhere: %+v", routing)
	}
}
