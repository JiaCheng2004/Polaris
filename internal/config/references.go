package config

import "strings"

// checkReferences looks for model names that lead to no model.
//
// Routing skips such a name in a fallback rule without a word, so an operator
// would learn during an outage that the fallback does not exist. That makes it
// an error in production. Everywhere else it is a warning.
func (r *resolver) checkReferences(cfg *Config) {
	fallback := r.report.warn
	if cfg.Deployment.Profile == DeploymentProduction {
		fallback = r.report.reject
	}
	for index, rule := range cfg.Routing.Fallbacks {
		path := item("routing.fallbacks", index)
		r.checkModel(cfg, join(path, "from"), rule.From, fallback)
		for target, id := range rule.To {
			r.checkModel(cfg, item(join(path, "to"), target), id, fallback)
		}
	}
	if semantic := cfg.Cache.ResponseCache.Semantic; semantic.Enabled {
		r.checkName(cfg, "runtime.cache.response_cache.semantic.embedding_model", semantic.EmbeddingModel)
	}
	for index, policy := range cfg.Guardrails.Policies {
		path := join(item("runtime.guardrails.policies", index), "detectors.llm_judge.model")
		r.checkName(cfg, path, policy.Detectors["llm_judge"].Model)
	}
	for provider, settings := range cfg.Providers {
		for name, model := range settings.Models {
			r.checkPipeline(cfg, provider, join(join(join("providers", provider), "models.overrides"), name), model.AudioPipeline)
		}
	}
}

// checkPipeline checks the models behind an audio model. They belong to the same
// provider, do not have to be configured, and may be written without its name.
func (r *resolver) checkPipeline(cfg *Config, provider, path string, pipeline AudioPipelineConfig) {
	for key, model := range map[string]string{
		"chat_model": pipeline.ChatModel,
		"stt_model":  pipeline.STTModel,
		"tts_model":  pipeline.TTSModel,
	} {
		id := provider + "/" + strings.TrimPrefix(model, provider+"/")
		if _, known := r.catalog.Lookup(id); !known && model != "" {
			r.checkModel(cfg, join(join(path, "audio_pipeline"), key), id, r.report.warn)
		}
	}
}

// checkName checks a name that may also be an alias or a selector.
func (r *resolver) checkName(cfg *Config, path, name string) {
	_, alias := cfg.Routing.Aliases[name]
	_, selector := cfg.Routing.Selectors[name]
	if !alias && !selector {
		r.checkModel(cfg, path, name, r.report.warn)
	}
}

// checkModel calls report unless id is the provider/model id of a configured
// model. Validation rejects ids of another form.
func (r *resolver) checkModel(cfg *Config, path, id string, report func(path, format string, args ...any)) {
	provider, model, canonical := strings.Cut(id, "/")
	if _, configured := cfg.Providers[provider].Models[model]; configured || !canonical {
		return
	}
	if r.disabled[provider] {
		r.report.warn(path, "refers to %s, whose provider is disabled", id)
		return
	}
	report(path, "refers to %s, which is not a configured model%s", id, didYouMean(id, configuredModels(cfg)))
}

func configuredModels(cfg *Config) []string {
	var ids []string
	for provider, settings := range cfg.Providers {
		for model := range settings.Models {
			ids = append(ids, provider+"/"+model)
		}
	}
	return ids
}
