package polaris

#Duration: =~"^(0|(([0-9]+(\\.[0-9]*)?|\\.[0-9]+)(ns|us|µs|μs|ms|s|m|h))+|\\$\\{[A-Z0-9_]+\\})$"
#RateLimit: =~"^(0*[1-9][0-9]*/(s|sec|second|m|min|minute|h|hour|d|day)|\\$\\{[A-Z0-9_]+\\})$"
#ModelPattern: =~"^([^\\s?\\[\\]{}\\\\]+|\\$\\{[A-Z0-9_]+\\})$"
#HashedSecret: =~"^(|sha256:[0-9a-f]{64}|\\$\\{[A-Z0-9_]+\\})$"
#SecretValue: =~"^.{32,}$" | =~"^\\$\\{[A-Z0-9_]+\\}$"
#HTTPURL: =~"^https?://[^/?#@]+(/[^?#]*)?$"
#ProviderURL: =~"^(https?|wss?)://[^/?#@]+(/[^?#]*)?$"
#Modality: "chat" | "embed" | "image" | "video" | "voice" | "audio" | "files"
#Capability: "vision" | "function_calling" | "streaming" | "json_mode" | "audio_input" | "audio_output" | "pdf_input" | "document_input" | "file_reference" | "video_input" | "generation" | "editing" | "multi_reference" | "tts" | "stt" | "text_to_video" | "image_to_video" | "last_frame" | "reference_images" | "native_audio" | "reasoning" | "hosted_tool_web_search" | "hosted_tool_code_interpreter" | "hosted_tool_computer_use" | "hosted_tool_file_search" | "hosted_tool_image_generation" | "hosted_tool_mcp" | "hosted_tool_url_context" | "anthropic_messages"
#FileS3: {
	endpoint?: string
	bucket?: string
	region?: string
	access_key_id?: string
	secret_access_key?: string
	session_token?: string
	use_ssl?: bool
	ca_file?: string
	server_name?: string
	client_cert_file?: string
	client_key_file?: string
}
#RetainedFileStorageAuthority: {
	blob_store: "disk" | "s3"
	deployment_id: =~"^[a-z0-9][a-z0-9._-]{0,63}$"
	disk_path?: string
	s3?: #FileS3
	if blob_store == "disk" {
		disk_path: string & !=""
	}
	if blob_store == "s3" {
		s3: {
			endpoint: string & !=""
			bucket: string & !=""
		}
	}
}

#Config: {
	version: 3
	imports?: [...string & !=""]
	runtime?: #Runtime
	providers?: [string & !=""]: #Provider
	routing?: #Routing
}

#Runtime: {
	deployment: {
		profile: *"evaluation" | "production"
		environment: *"local" | =~"^[a-z0-9]+$"
	}
	server: {
		host?: string
		port?: int & >=1 & <=65535
		read_timeout?: #Duration
		read_header_timeout?: #Duration
		write_timeout?: #Duration
		idle_timeout?: #Duration
		drain_delay?: #Duration
		shutdown_timeout?: #Duration
		max_body_bytes: *67108864 | (int & >0)
		max_header_bytes?: int & >0
		cors?: {
			enabled?: bool
			allowed_origins?: [...string & !=""]
			allowed_headers?: [...string & !=""]
			allowed_methods?: [...string & !=""]
			exposed_headers?: [...string & !=""]
			allow_credentials?: bool
			max_age?: #Duration
		}
	}
	auth?: {
		mode?: "none" | "static" | "external" | "virtual_keys" | "multi-user" | "project"
		bootstrap_admin_key_hash?: #HashedSecret
		static_keys?: [...#StaticKey]
		external?: {
			provider?: "signed_headers"
			shared_secret?: string
			max_clock_skew?: #Duration
		}
		api_keys?: {
			active_pepper_id?: string & !=""
			peppers?: [string & !=""]: #SecretValue
		}
	}
	store?: {
		driver?: "sqlite" | "postgres"
		dsn?: string
		max_connections?: int & >=1 & <=2147483647
		log_retention_days?: int & >=1 & <=36500
		audit_retention_days?: int & >=1 & <=36500
		log_buffer_size?: int & >=1
		log_flush_interval?: #Duration
	}
	cache?: {
		driver?: "memory" | "redis" | "valkey"
		url?: string
		tls?: {
			ca_file?: string
			cert_file?: string
			key_file?: string
			server_name?: string
		}
		rate_limit?: {
			enabled?: bool
			default?: #RateLimit
			fail_mode?: "open" | "closed"
		}
		response_cache?: {
			enabled?: bool
			ttl?: #Duration
			max_entries_per_model?: int & >=0
			similarity_threshold?: number & >=0 & <=1
			semantic?: {
				enabled?: bool
				embedding_model?: string
				max_turns?: int & >=0
				max_temperature?: number & >=0 & <=2
			}
		}
	}
	control_plane?: {
		enabled?: bool
		admission?: {
			default_reservation_nanos?: int & >=0
			operation_reservations?: ["interactions" | "chat_completions" | "responses" | "messages" | "embeddings" | "images" | "videos" | "voice" | "realtime"]: int & >0
			hold_duration?: #Duration
		}
	}
	tools?: {
		enabled?: bool
	}
	mcp?: {
		enabled?: bool
		auth?: [...("api_key" | "oauth")]
		oauth?: {
			resource_uri?: #HTTPURL
			authorization_servers?: [...#HTTPURL]
			jwks_cache_ttl?: #Duration
		}
	}
	files: {
		enabled: *true | bool
		ingestion: {
			max_upload_bytes: *52428800 | (int & >=0 & <=1073741824)
			allowed_mime?: [...string & !=""]
			allow_url?: bool
		}
		storage?: {
			inline_max_bytes?: int & >=0
			max_project_bytes?: int & >=0
			max_project_files?: int & >=0
			max_staged_bytes_per_project?: int & >=0
			blob_store?: "none" | "disk" | "s3"
			deployment_id?: =~"^[a-z0-9][a-z0-9._-]{0,63}$"
			disk_path?: string
			s3?: #FileS3
			retained_authorities?: [...#RetainedFileStorageAuthority]
		}
		downloads?: {
			token_ttl?: #Duration
		}
		ssrf?: {
			allowed_schemes?: [...("http" | "https")]
			deny_hosts?: [...string & !=""]
		}
		materialization?: {
			inline_fallback_max?: int & >=0
		}
		lifecycle?: {
			active_key_id?: =~"^[a-z0-9][a-z0-9._-]{0,63}$"
			keys?: [=~"^[a-z0-9][a-z0-9._-]{0,63}$"]: #SecretValue
			upload_grace_period?: #Duration
			default_ttl?: #Duration
			max_ttl?: #Duration
		}
	}
	pricing?: {
		file?: string
		reload_interval_seconds?: int & >=0
		fail_on_missing?: bool
	}
	observability?: {
		metrics?: {
			enabled?: bool
			path?: string & =~"^(/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)+$" & !~"^/(health|ready|v1|mcp)(/|$)"
			listen_address?: string & !=""
		}
		logging?: {
			level?: "debug" | "info" | "warn" | "error"
			format?: "json" | "text"
		}
		traces?: {
			enabled?: bool
			endpoint?: string
			insecure?: bool
			service_name?: string
			sample_ratio?: number & >=0 & <=1
			genai?: bool
		}
		audit?: {
			enabled?: bool
		}
	}
	reliability?: {
		retry_budget_ratio?: number & >0 & <=1
		attempt_budget?: {
			max_attempts?: int & >=1 & <=32
			request_deadline?: #Duration
			stream_idle_timeout?: #Duration
		}
		shed?: {
			enabled?: bool
			global_max_inflight?: int & >=0
			per_provider_max_inflight?: int & >=0
		}
		breaker_defaults?: {
			error_rate?: number & >=0 & <=1
			min_samples?: int & >=0
			open_for?: #Duration
			half_open_probes?: int & >=0
		}
		idempotency?: {
			enabled?: bool
			ttl?: #Duration
		}
	}
	guardrails?: {
		enabled?: bool
		policies?: [...#GuardrailPolicy]
	}
	provider_manifests?: {
		enabled?: bool
		directory?: string & !=""
		max_evidence_age?: #Duration
		allow_quarantined?: bool
		allow_preview?: bool
		allow_experimental?: bool
		allow_deprecated?: bool
		allow_faithful_emulation?: bool
		contexts?: [string & !=""]: {
			deployment?: string & !=""
			region?: string & !=""
		}
		model_digests?: [=~"^[^/]+/.+$"]: string & !=""
	}
	security?: {
		dangerously_allow_insecure_dependency_transport?: bool
		token_signing?: {
			active_key_id?: string & !=""
			keys?: [string & !=""]: #SecretValue
		}
	}
	_effectiveUploadBytes: files.ingestion.max_upload_bytes
	if files.ingestion.max_upload_bytes == 0 {
		_effectiveUploadBytes: 52428800
	}
	_minimumMultipartBodyBytes: _effectiveUploadBytes + 1048576
	if files.enabled == true {
		server: max_body_bytes: >=_minimumMultipartBodyBytes
	}
	if deployment.profile == "production" {
		observability: audit: enabled?: true
		observability: metrics: listen_address?: string & !=""
		cache?: response_cache?: semantic?: enabled?: false
	}
}

#StaticKey: {
	name: string & !=""
	key_hash: =~"^(sha256:[0-9a-f]{64}|\\$\\{[A-Z0-9_]+\\})$"
	rate_limit?: #RateLimit
	allowed_models: [string & !="", ...string & !=""]
}

#GuardrailPolicy: {
	name: string & !=""
	phase: "request" | "response" | "both"
	action: "observe" | "redact" | "block"
	fail_mode: "open" | "closed"
	match: {
		model: #ModelPattern
	}
	detectors: {
		pii?: {
			types?: [...("email" | "phone" | "ssn" | "credit_card" | "ipv4" | "ipv6" | "iban")]
		}
		secrets?: {
			types?: [...("aws_access_key" | "github_pat" | "slack_token" | "openai_api_key" | "anthropic_api_key" | "google_api_key" | "jwt" | "pem" | "gcp_sa" | "high_entropy")]
		}
		prompt_injection?: {
			threshold?: number & >=0 & <=1
		}
		content?: {
			terms: [string & !="", ...string & !=""]
		}
		webhook?: {
			url: #HTTPURL
			timeout_ms: int & >=1 & <=30000
		}
		llm_judge?: {
			model: =~"^[^/]+/.+$"
			prompt?: string
			timeout_ms: int & >=1 & <=30000
		}
	}
}

#ProviderCredentials: {
	api_key?: string
	access_key_id?: string
	access_key_secret?: string
	session_token?: string
	app_id?: string
	speech_api_key?: string
	speech_access_token?: string
	credentials_file?: string
	project_name?: string
	project_id?: string
	location?: string
}

#ProviderTransport: {
	base_url?: #HTTPURL
	files_base_url?: #HTTPURL
	timeout?: #Duration
	retry?: {
		max_attempts?: int & >=0
		initial_delay?: #Duration
	}
}

#ProviderCleanupAuthority: {
	deployment_id: =~"^[a-z0-9][a-z0-9._-]{0,63}$"
	credentials: #ProviderCredentials
	transport?: #ProviderTransport
}

#ProviderRuntimeAuthority: {
	deployment_id: =~"^[a-z0-9][a-z0-9._-]{0,63}$"
	retain_until: =~"^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"
	credentials: #ProviderCredentials
	transport?: #ProviderTransport
	models: {
		use?: [...string & !=""]
		overrides?: [string & !=""]: #ModelOverride
	}
}

#ProviderBilling: ({tier: "batch" | "flex" | "priority" | "standard"} | {deployment: =~"^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$"}) & {
	tier?: "batch" | "flex" | "priority" | "standard"
	deployment?: =~"^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$"
}

#Provider: {
	enabled?: bool
	deployment_id?: =~"^[a-z0-9][a-z0-9._-]{0,63}$"
	billing?: #ProviderBilling
	credentials?: #ProviderCredentials
	transport?: #ProviderTransport
	cleanup_authorities?: [#ProviderCleanupAuthority, ...#ProviderCleanupAuthority]
	runtime_authorities?: [#ProviderRuntimeAuthority, ...#ProviderRuntimeAuthority]
	models?: {
		use?: [...string & !=""]
		overrides?: [string & !=""]: #ModelOverride
	}
}

#ModelOverride: {
	modality?: #Modality
	capabilities?: [...#Capability]
	context_window?: int & >=0
	max_output_tokens?: int & >=0
	output_formats?: [...string & !=""]
	min_duration_ms?: int & >=0
	max_duration_ms?: int & >=0
	sample_rates_hz?: [...int & >=1]
	dimensions?: int & >=0
	endpoint?: #ProviderURL
	max_duration?: int & >=0
	allowed_durations?: [...int & >=1]
	aspect_ratios?: [...string & !=""]
	resolutions?: [...string & !=""]
	cancelable?: bool
	voices?: [...string & !=""]
	formats?: [...string & !=""]
	audio_pipeline?: {
		chat_model?: string
		stt_model?: string
		tts_model?: string
	}
	realtime_session?: {
		transport?: "bytedance_dialog" | "openai_realtime"
		auth?: "" | "access_token" | "api_key"
		url?: #ProviderURL
		model?: string
		resource_id?: string
		app_key?: string
	}
	session_ttl?: #Duration
}

#Routing: {
	fallbacks?: [...{
		from: =~"^[^/]+/.+$"
		to: [=~"^[^/]+/.+$", ...=~"^[^/]+/.+$"]
	}]
	aliases?: [string & !=""]: string & !=""
	selectors?: [string & !=""]: {
		modality: #Modality
		capabilities?: [...#Capability]
		providers?: [...string & !=""]
		exclude_providers?: [...string & !=""]
		statuses?: [...("ga" | "preview" | "experimental")]
		verification_classes?: [...("strict" | "opt_in" | "skipped")]
		prefer?: [...string & !=""]
		cost_tier?: "" | "low" | "balanced" | "premium"
		latency_tier?: "" | "fast" | "balanced" | "best_quality"
	}
	policies?: [...{
		match?: {
			model?: #ModelPattern
			modality?: #Modality
		}
		strategy?: "static" | "round_robin" | "least_latency" | "cost_optimized" | "adaptive"
		weights?: {
			success?: number & >=0
			latency?: number & >=0
			cost?: number & >=0
		}
		hedge?: {
			delay_ms?: int & >=0
			max_extra?: int & >=0
		}
	}]
}
