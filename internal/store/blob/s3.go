package blob

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/store/internal/clienttls"
	"github.com/JiaCheng2004/Polaris/internal/transport"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type S3Options struct {
	Endpoint        string
	Bucket          string
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	UseSSL          bool
	TLS             TLSOptions
}

// TLSOptions add a private authority, a client certificate or another server name to a
// connection with UseSSL.
type TLSOptions = clienttls.Options

type S3Store struct {
	client *minio.Client
	bucket string
}

func NewS3Store(opts S3Options) (*S3Store, error) {
	endpoint, secure, err := normalizeS3Endpoint(opts.Endpoint, opts.UseSSL)
	if err != nil {
		return nil, err
	}
	bucket := strings.TrimSpace(opts.Bucket)
	if bucket == "" {
		return nil, errors.New("s3 blob bucket is required")
	}
	baseTransport, err := minio.DefaultTransport(secure)
	if err != nil {
		return nil, fmt.Errorf("create s3 transport: %w", err)
	}
	switch {
	case secure:
		baseTransport.TLSClientConfig = cmp.Or(baseTransport.TLSClientConfig, &tls.Config{})
		if err := opts.TLS.Apply(baseTransport.TLSClientConfig); err != nil {
			return nil, fmt.Errorf("s3 TLS: %w", err)
		}
	case opts.TLS != TLSOptions{}:
		return nil, errors.New("s3 TLS options require use_ssl")
	}
	client, err := minio.New(endpoint, &minio.Options{
		Creds:      credentials.NewStaticV4(opts.AccessKeyID, opts.SecretAccessKey, opts.SessionToken),
		Secure:     secure,
		Region:     strings.TrimSpace(opts.Region),
		Transport:  transport.WrapRoundTripper(baseTransport),
		MaxRetries: 1,
	})
	if err != nil {
		return nil, fmt.Errorf("create s3 blob client: %w", err)
	}
	return &S3Store{client: client, bucket: bucket}, nil
}

func (s *S3Store) Put(ctx context.Context, key string, body io.Reader, size int64, mime string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	if _, err := s.client.PutObject(ctx, s.bucket, key, body, size, minio.PutObjectOptions{ContentType: mime}); err != nil {
		return fmt.Errorf("put s3 blob: %w", err)
	}
	return nil
}

func (s *S3Store) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if err := checkKey(key); err != nil {
		return nil, 0, err
	}
	body, info, _, err := (minio.Core{Client: s.client}).GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		if minio.ToErrorResponse(err).Code == minio.NoSuchKey {
			return nil, 0, ErrNotFound
		}
		return nil, 0, fmt.Errorf("get s3 blob: %w", err)
	}
	return body, info.Size, nil
}

func (s *S3Store) Delete(ctx context.Context, key string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	if err := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("delete s3 blob: %w", err)
	}
	// A large object is sent in parts. Those of an upload that broke off are no object,
	// but take space.
	if err := s.client.RemoveIncompleteUpload(ctx, s.bucket, key); err != nil {
		switch minio.ToErrorResponse(err).StatusCode {
		case http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusNotImplemented:
			// The access key or the service does not allow it. The object is gone.
			slog.DebugContext(ctx, "parts of broken-off uploads cannot be deleted", "bucket", s.bucket, "error", err)
			return nil
		}
		return fmt.Errorf("delete parts of an s3 blob: %w", err)
	}
	return nil
}

func normalizeS3Endpoint(raw string, defaultSecure bool) (string, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false, errors.New("s3 blob endpoint is required")
	}
	secure := defaultSecure
	if strings.Contains(trimmed, "://") {
		parsed, err := url.Parse(trimmed)
		if err != nil {
			// URL parser errors may quote userinfo accidentally placed in the
			// endpoint. Credentials have dedicated fields and must not be echoed.
			return "", false, errors.New("s3 blob endpoint is invalid")
		}
		switch strings.ToLower(parsed.Scheme) {
		case "http":
			secure = false
		case "https":
			secure = true
		default:
			return "", false, fmt.Errorf("unsupported s3 blob endpoint scheme %q", parsed.Scheme)
		}
		if secure != defaultSecure {
			return "", false, fmt.Errorf("s3 blob endpoint scheme %q contradicts use_ssl=%t", parsed.Scheme, defaultSecure)
		}
		if parsed.User != nil || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
			return "", false, errors.New("s3 blob endpoint must contain only an http(s) scheme and host[:port]")
		}
		trimmed = parsed.Host
	} else {
		if strings.ContainsAny(trimmed, "/?#@\r\n\t ") {
			return "", false, errors.New("s3 blob endpoint must contain only host[:port]")
		}
		parsed, err := url.Parse("//" + trimmed)
		if err != nil || parsed.User != nil || parsed.Hostname() == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			if err != nil {
				return "", false, errors.New("s3 blob endpoint is invalid")
			}
			return "", false, errors.New("s3 blob endpoint must contain only host[:port]")
		}
		trimmed = parsed.Host
	}
	return trimmed, secure, nil
}
