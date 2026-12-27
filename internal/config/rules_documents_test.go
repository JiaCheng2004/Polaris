package config

// completeEvaluation has a value for every setting, except those of the production profile
// only, and uses every feature. SOON stands for a time in the near future.
const completeEvaluation = `version: 3
imports: []
runtime:
  deployment: {profile: evaluation, environment: test}
  server:
    host: 127.0.0.1
    port: 8080
    read_timeout: 1m
    read_header_timeout: 10s
    write_timeout: 1m
    idle_timeout: 2m
    drain_delay: 1s
    shutdown_timeout: 30s
    max_body_bytes: 2097152
    max_header_bytes: 1048576
    cors: {enabled: true, allowed_origins: ["https://app.example.com"], allowed_headers: [Authorization], allowed_methods: [GET], exposed_headers: [X-Request-ID], allow_credentials: true, max_age: 1m}
  auth:
    mode: external
    bootstrap_admin_key_hash: sha256:2222222222222222222222222222222222222222222222222222222222222222
    external: {provider: signed_headers, shared_secret: secret, max_clock_skew: 1m}
    static_keys:
      - {name: a, key_hash: "sha256:0000000000000000000000000000000000000000000000000000000000000000", rate_limit: 10/min, allowed_models: ["*"]}
      - {name: b, key_hash: "sha256:1111111111111111111111111111111111111111111111111111111111111111", allowed_models: ["openai/*"]}
  security: {token_signing: {active_key_id: k1, keys: {k1: 0123456789abcdef0123456789abcdef}}}
  control_plane: {enabled: true, admission: {default_reservation_nanos: 1, operation_reservations: {videos: 5}, hold_duration: 1h}}
  store: {driver: sqlite, dsn: polaris.db, max_connections: 5, log_retention_days: 30, audit_retention_days: 90, log_buffer_size: 100, log_flush_interval: 1s}
  cache:
    driver: valkey
    url: rediss://cache.example.com
    tls: {ca_file: /ca.pem, cert_file: /cert.pem, key_file: /key.pem, server_name: cache.example.com}
    rate_limit: {enabled: true, default: 60/min, fail_mode: open}
    response_cache:
      {enabled: true, ttl: 1m, max_entries_per_model: 10, similarity_threshold: 0.9, semantic: {enabled: true, embedding_model: openai/embed, max_turns: 1, max_temperature: 0.5}}
  pricing: {file: rules_test.go, reload_interval_seconds: 1, fail_on_missing: true}
  provider_manifests:
    {enabled: true, directory: ., max_evidence_age: 24h, contexts: {openai: {deployment: d, region: r}}, model_digests: {openai/m: digest}}
  files:
    enabled: true
    ingestion: {max_upload_bytes: 1048576, allowed_mime: [text/plain], allow_url: true}
    storage:
      inline_max_bytes: 1024
      max_project_bytes: 10
      max_project_files: 10
      max_staged_bytes_per_project: 10
      blob_store: s3
      deployment_id: active
      s3: {endpoint: "https://s3.example.com", bucket: b, region: r, access_key_id: i, secret_access_key: s, session_token: t, use_ssl: true, ca_file: /ca, server_name: s3.example.com, client_cert_file: /cert, client_key_file: /key}
      retained_authorities:
        - {blob_store: disk, deployment_id: old, disk_path: /old}
        - {blob_store: s3, deployment_id: older, s3: {endpoint: "http://localhost:9000", bucket: b}}
    downloads: {token_ttl: 1m}
    ssrf: {allowed_schemes: [https], deny_hosts: [internal.example.com]}
    materialization: {inline_fallback_max: 10}
    lifecycle: {active_key_id: k1, keys: {k1: 0123456789abcdef0123456789abcdef}, upload_grace_period: 1h, default_ttl: 24h, max_ttl: 48h}
  observability:
    metrics: {enabled: true, path: /metrics, listen_address: "127.0.0.1:9090"}
    logging: {level: info, format: json}
    traces: {enabled: true, endpoint: "https://collector.example.com", insecure: false, service_name: polaris, sample_ratio: 0.1, genai: true}
    audit: {enabled: true}
  reliability:
    shed: {enabled: true, global_max_inflight: 10, per_provider_max_inflight: 5}
    breaker_defaults: {error_rate: 0.5, min_samples: 20, open_for: 30s, half_open_probes: 3}
    idempotency: {enabled: true, ttl: 24h}
    attempt_budget: {max_attempts: 4, request_deadline: 15m, stream_idle_timeout: 90s}
    retry_budget_ratio: 0.2
  tools: {enabled: true}
  mcp:
    enabled: true
    auth: [api_key, oauth]
    oauth: {authorization_servers: ["https://login.example.com"], resource_uri: "https://polaris.example.com/mcp", jwks_cache_ttl: 1h}
  guardrails:
    enabled: true
    policies:
      - name: all
        phase: both
        action: block
        fail_mode: closed
        match: {model: "*"}
        detectors:
          pii: {types: [email]}
          secrets: {types: [jwt]}
          prompt_injection: {threshold: 0.5}
          content: {terms: [x]}
          webhook: {url: "https://guard.example.com", timeout_ms: 1000}
          llm_judge: {model: openai/m, prompt: p, timeout_ms: 1000}
routing:
  aliases: {default: openai/m}
  selectors:
    fast: {modality: chat, capabilities: [streaming], providers: [openai], exclude_providers: [xai], statuses: [ga], verification_classes: [strict], prefer: [openai/m], cost_tier: low, latency_tier: fast}
  fallbacks: [{from: openai/m, to: [openai/n]}]
  policies: [{match: {model: "openai/*", modality: chat}, strategy: static, weights: {success: 1, latency: 1, cost: 1}, hedge: {delay_ms: 10, max_extra: 1}}]
providers:
  openai:
    deployment_id: active
    billing: {tier: priority, deployment: eu}
    credentials: {api_key: key}
    transport: {base_url: "https://api.example.com/v1", files_base_url: "https://files.example.com", timeout: 1m, retry: {max_attempts: 2, initial_delay: 1s}}
    cleanup_authorities:
      - {deployment_id: old, credentials: {api_key: old}, transport: {base_url: "https://api.example.com/v1", timeout: 1m, retry: {max_attempts: 1, initial_delay: 1s}}}
      - {deployment_id: older, credentials: {api_key: older}}
    runtime_authorities:
      - {deployment_id: old, retain_until: SOON, credentials: {api_key: old}, transport: {base_url: "https://api.example.com/v1", timeout: 1m, retry: {max_attempts: 1, initial_delay: 1s}}, models: {overrides: {film: {modality: video}, words: {modality: voice, capabilities: [streaming]}, talk: {modality: audio}}}}
      - {deployment_id: oldest, retain_until: SOON, credentials: {api_key: oldest}, models: {overrides: {film: {modality: video}}}}
    models:
      overrides:
        m: {modality: chat, capabilities: [streaming], context_window: 100, max_output_tokens: 50, endpoint: "https://chat.example.com"}
        n: {modality: chat}
        embed: {modality: embed, dimensions: 5}
        film: {modality: video, min_duration_ms: 5, max_duration_ms: 10, max_duration: 8, allowed_durations: [4, 8], aspect_ratios: ["16:9"], resolutions: [720p], cancelable: true}
        words: {modality: voice, output_formats: [json], sample_rates_hz: [16000], voices: [a], formats: [mp3]}
        talk: {modality: audio, session_ttl: 5m, realtime_session: {transport: openai_realtime, url: "wss://talk.example.com"}}
        pipe: {modality: audio, audio_pipeline: {chat_model: a/b, stt_model: a/c, tts_model: a/d}}
  xai:
    credentials: {api_key: key}
    models: {use: [grok-4.7]}
  bytedance:
    credentials: {app_id: a, speech_api_key: s}
    models: {overrides: {talk: {modality: audio, realtime_session: {transport: bytedance_dialog, model: m, auth: api_key}}}}
  bedrock:
    credentials: {access_key_id: i, access_key_secret: s, location: us-east-1}
    models: {overrides: {m: {modality: chat}}}
  qwen:
    credentials: {api_key: key}
    transport: {files_base_url: "https://files.example.com"}
    cleanup_authorities: [{deployment_id: old, credentials: {api_key: old}, transport: {files_base_url: "https://files.example.com"}}]
    models: {overrides: {m: {modality: chat, capabilities: [file_reference]}}}
  google-vertex:
    credentials: {project_id: p, location: l, credentials_file: /run/active.json}
    runtime_authorities:
      - {deployment_id: old, retain_until: SOON, credentials: {project_id: p, location: l, credentials_file: /run/old.json}, models: {overrides: {film: {modality: video}}}}
    models: {overrides: {film: {modality: video}}}
`

const completeProduction = `version: 3
runtime:
  deployment: {profile: production}
  server: {host: 0.0.0.0, port: 8080, max_body_bytes: 67108864}
  auth: {mode: project, api_keys: {active_pepper_id: p1, peppers: {p1: 0123456789abcdef0123456789abcdef}}}
  security: {token_signing: {active_key_id: k1, keys: {k1: 0123456789abcdef0123456789abcdef}}}
  control_plane: {enabled: true, admission: {default_reservation_nanos: 1, hold_duration: 1h}}
  store: {driver: postgres, dsn: "postgres://polaris:secret@db.example.com/polaris?sslmode=verify-full"}
  cache: {driver: valkey, url: "rediss://:secret@cache.example.com", rate_limit: {enabled: true, default: 60/min, fail_mode: closed}}
  pricing: {fail_on_missing: true}
  provider_manifests: {enabled: true, directory: .}
  files:
    enabled: true
    ingestion: {max_upload_bytes: 1048576}
    storage:
      {inline_max_bytes: 0, max_project_bytes: 100, max_project_files: 10, max_staged_bytes_per_project: 10, blob_store: s3, deployment_id: active, s3: {endpoint: s3.example.com, bucket: b, access_key_id: i, secret_access_key: s, use_ssl: true}}
    lifecycle: {active_key_id: k1, keys: {k1: 0123456789abcdef0123456789abcdef}, default_ttl: 24h, max_ttl: 48h}
  observability: {metrics: {listen_address: "127.0.0.1:9090"}, audit: {enabled: true}, traces: {enabled: true, endpoint: "https://collector.example.com"}}
  reliability: {shed: {enabled: true, global_max_inflight: 10, per_provider_max_inflight: 5}, idempotency: {enabled: true, ttl: 24h}}
  guardrails: {enabled: true, policies: [{name: a, phase: both, action: block, fail_mode: closed, match: {model: "*"}, detectors: {webhook: {url: "https://guard.example.com", timeout_ms: 5}}}]}
providers:
  openai:
    deployment_id: active
    credentials: {api_key: key}
    models: {overrides: {chat: {modality: chat, max_output_tokens: 10}, talk: {modality: audio, max_output_tokens: 10, realtime_session: {transport: openai_realtime}}, embed: {modality: embed}}}
  google-vertex:
    deployment_id: active
    credentials: {project_id: p, location: l, credentials_file: /run/key.json}
    models: {overrides: {film: {modality: video}}}
`
