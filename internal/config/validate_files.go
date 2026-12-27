package config

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
)

func validateFiles(runtime section, cfg *Config) {
	files, s := cfg.Files, runtime.at("files")
	upload := files.Ingestion.MaxUploadBytes
	s.check(upload >= 0 && upload <= MaxFileUploadBytes, "ingestion.max_upload_bytes", "must be between zero and %d bytes", MaxFileUploadBytes)
	s.noBlanks("ingestion.allowed_mime", files.Ingestion.AllowedMime)
	if files.Enabled {
		limit := EffectiveMaxFileUploadBytes(upload)
		runtime.check(limit <= math.MaxInt64-MultipartEnvelopeOverheadBytes && cfg.Server.MaxBodyBytes >= limit+MultipartEnvelopeOverheadBytes,
			"server.max_body_bytes", "must be at least files.ingestion.max_upload_bytes plus %d bytes of multipart envelope overhead", MultipartEnvelopeOverheadBytes)
		s.check(files.Storage.InlineMaxBytes <= limit, "storage.inline_max_bytes", "must not exceed files.ingestion.max_upload_bytes")
	}
	validateFileStorage(s.at("storage"), cfg)
	s.notNegative("downloads.token_ttl", int64(files.Downloads.TokenTTL))
	s.notNegative("materialization.inline_fallback_max", files.Materialize.InlineFallbackMax)
	for index, scheme := range files.SSRF.AllowedSchemes {
		s.oneOf(item("ssrf.allowed_schemes", index), strings.ToLower(scheme), "http", "https")
	}
	s.noBlanks("ssrf.deny_hosts", files.SSRF.DenyHosts)
	validateFileLifecycle(s.at("lifecycle"), files.Lifecycle)
	if files.Enabled {
		validateKeyRing(s.at("lifecycle"), "active_key_id", files.Lifecycle.ActiveKeyID, "keys", files.Lifecycle.Keys)
	}
}

func validateFileLifecycle(s section, lifecycle FileLifecycleConfig) {
	s.check(lifecycle.UploadGracePeriod >= 0 && lifecycle.UploadGracePeriod <= 24*time.Hour, "upload_grace_period", "must be between zero and 24h")
	s.notNegative("default_ttl", int64(lifecycle.DefaultTTL))
	s.notNegative("max_ttl", int64(lifecycle.MaxTTL))
	s.check(lifecycle.MaxTTL <= 0 || lifecycle.DefaultTTL <= lifecycle.MaxTTL, "default_ttl", "must not exceed max_ttl")
	for id, secret := range lifecycle.Keys {
		validateDeploymentID(s, join("keys", id), id)
		s.check(len(secret) >= 32, join("keys", id), "must contain at least 32 bytes")
	}
}

func validateDeploymentID(s section, key, id string) {
	s.check(deploymentIDPattern.MatchString(id), key, "must match %s", deploymentIDPattern)
}

func validateFileStorage(s section, cfg *Config) {
	storage := cfg.Files.Storage
	s.notNegative("inline_max_bytes", storage.InlineMaxBytes)
	s.notNegative("max_project_bytes", storage.MaxProjectBytes)
	s.notNegative("max_project_files", storage.MaxProjectFiles)
	s.notNegative("max_staged_bytes_per_project", storage.MaxStagedBytes)
	s.check(storage.MaxProjectBytes <= 0 || storage.MaxStagedBytes <= storage.MaxProjectBytes, "max_staged_bytes_per_project", "must not exceed max_project_bytes")

	active := FileStorageAuthorityConfig{
		BlobStore:    storage.BlobStore,
		DeploymentID: storage.DeploymentID,
		DiskPath:     storage.DiskPath,
		S3:           storage.S3,
	}
	enabled := active.BlobStore != "" && active.BlobStore != "none"
	if enabled {
		s.oneOf("blob_store", active.BlobStore, "disk", "none", "s3")
		validateFileStorageAuthority(s, cfg, active)
	}
	if enabled && (cfg.Deployment.Profile == DeploymentProduction || len(storage.RetainedAuthorities) > 0) {
		validateDeploymentID(s, "deployment_id", active.DeploymentID)
	}
	for index, authority := range storage.RetainedAuthorities {
		s := s.at(item("retained_authorities", index))
		s.oneOf("blob_store", authority.BlobStore, "disk", "s3")
		validateFileStorageAuthority(s, cfg, authority)
		validateDeploymentID(s, "deployment_id", authority.DeploymentID)
		if enabled {
			s.check(!sameID(authority.DeploymentID, active.DeploymentID), "deployment_id", "must differ from the active files.storage.deployment_id")
			s.check(!sameFileStorageConnection(authority, active), "", "duplicates the exact connection configuration of the active files.storage authority")
		}
		for earlier, other := range storage.RetainedAuthorities[:index] {
			s.check(!sameID(authority.DeploymentID, other.DeploymentID), "deployment_id", "duplicates retained_authorities[%d].deployment_id", earlier)
			s.check(!sameFileStorageConnection(authority, other), "", "duplicates the exact connection configuration of retained_authorities[%d]", earlier)
		}
	}
}

func sameID(left, right string) bool { return left != "" && left == right }

func sameFileStorageConnection(left, right FileStorageAuthorityConfig) bool {
	if left.BlobStore != right.BlobStore {
		return false
	}
	switch left.BlobStore {
	case "disk":
		return left.DiskPath == right.DiskPath
	case "s3":
		return left.S3 == right.S3
	default:
		return false
	}
}

// validateFileStorageAuthority checks one place where file contents are kept.
func validateFileStorageAuthority(s section, cfg *Config, authority FileStorageAuthorityConfig) {
	switch authority.BlobStore {
	case "disk":
		s.check(authority.DiskPath != "", "disk_path", "is required when blob_store=disk")
		s.check(cfg.Deployment.Profile != DeploymentProduction, "blob_store", "must be s3 in production")
	case "s3":
		validateFileS3(s.at("s3"), cfg, authority.S3)
	}
}

func validateFileS3(s section, cfg *Config, s3 FileS3Config) {
	production := cfg.Deployment.Profile == DeploymentProduction
	s.check(s3.Endpoint != "", "endpoint", "is required when blob_store=s3")
	s.check(s3.Bucket != "", "bucket", "is required when blob_store=s3")
	hasID, hasSecret := s3.AccessKeyID != "", s3.SecretAccessKey != ""
	s.check(hasID == hasSecret, "access_key_id", "and secret_access_key must be configured together")
	s.check(s3.SessionToken == "" || hasID, "session_token", "requires access_key_id and secret_access_key")
	s.check(!production || (hasID && hasSecret), "", "credentials are required in production")

	scheme, err := s3EndpointScheme(s3.Endpoint)
	if err != nil {
		s.check(false, "endpoint", "is invalid: %v", err)
	}
	s.check(scheme != "http" || !s3.UseSSL, "endpoint", "uses http:// but use_ssl=true")
	s.check(scheme != "https" || s3.UseSSL, "endpoint", "uses https:// but use_ssl=false")
	s.check(!production || s3.UseSSL || cfg.Security.DangerouslyAllowInsecureDependencyTransport, "use_ssl", "must be true in production")

	validateTLSServerName(s, s3.ServerName)
	s.check((s3.ClientCertFile == "") == (s3.ClientKeyFile == ""), "client_cert_file", "and client_key_file must be configured together")
	configuresTLS := s3.CAFile != "" || s3.ServerName != "" || s3.ClientCertFile != "" || s3.ClientKeyFile != ""
	s.check(s3.UseSSL || !configuresTLS, "", "TLS authority fields require use_ssl=true")
}

// s3EndpointScheme returns the scheme of an endpoint, which may also be just
// host[:port].
func s3EndpointScheme(endpoint string) (string, error) {
	if strings.ContainsAny(endpoint, "\r\n\t ") {
		return "", errors.New("must not contain whitespace")
	}
	if endpoint == "" {
		return "", nil
	}
	address, hasScheme := endpoint, strings.Contains(endpoint, "://")
	if !hasScheme {
		address = "//" + endpoint
	}
	parsed, err := url.Parse(address)
	if err != nil {
		return "", errors.New("invalid URL syntax")
	}
	if hasScheme && parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("unsupported scheme %q", parsed.Scheme)
	}
	path := parsed.Path
	if hasScheme {
		path = strings.TrimPrefix(path, "/")
	}
	if parsed.User != nil || parsed.Hostname() == "" || path != "" || strings.ContainsAny(endpoint, "?#") {
		return "", errors.New("must contain only host[:port], optionally after http:// or https://")
	}
	return parsed.Scheme, nil
}
