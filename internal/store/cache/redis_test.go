package cache

import (
	"context"
	"crypto/tls"
	"net"
	"strings"
	"testing"
	"time"
)

func TestNewRedis(t *testing.T) {
	remote, err := NewRedis("rediss://:secret@cache.example.com:6379/0", TLSOptions{ServerName: "cache.internal"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = remote.Close() }()
	if settings := remote.client.Options().TLSConfig; settings.ServerName != "cache.internal" || settings.MinVersion < tls.VersionTLS12 {
		t.Errorf("TLS settings = %+v", settings)
	}

	const secret = "do-not-show-this-password"
	for name, test := range map[string]struct {
		url     string
		options TLSOptions
		want    string
	}{
		"no URL":                 {"", TLSOptions{}, "invalid"},
		"malformed URL":          {"rediss://:" + secret + "%zz@cache.example.com:6379/0", TLSOptions{}, "invalid"},
		"options without TLS":    {"redis://:" + secret + "@cache.example.com:6379/0", TLSOptions{ServerName: "cache.internal"}, "rediss://"},
		"file that is not there": {"rediss://:" + secret + "@cache.example.com:6379/0", TLSOptions{CAFile: "/does/not/exist"}, "ca_file"},
	} {
		if _, err := NewRedis(test.url, test.options); err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: error = %v, want %q", name, err, test.want)
		}
	}
}

func TestRedisCallsHaveATimeLimit(t *testing.T) {
	t.Parallel()
	// This server accepts connections and never answers.
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	url := "redis://" + server.Addr().String() + "/0"
	for name, test := range map[string]struct {
		url      string
		deadline time.Duration
		limit    time.Duration
	}{
		"deadline of the caller": {url: url, deadline: 100 * time.Millisecond, limit: 900 * time.Millisecond},
		"no deadline":            {url: url, deadline: time.Minute, limit: 2500 * time.Millisecond},
		"timeout from the URL":   {url: url + "?read_timeout=50ms", deadline: time.Minute, limit: 900 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, err := NewRedis(test.url, TLSOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			ctx, cancel := context.WithTimeout(t.Context(), test.deadline)
			defer cancel()
			began := time.Now()
			if _, _, err := client.Get(ctx, "key"); err == nil {
				t.Fatal("Get() succeeded without an answer")
			}
			if waited := time.Since(began); waited > test.limit {
				t.Fatalf("Get() took %v, want at most %v", waited, test.limit)
			}
		})
	}
}
