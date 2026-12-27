package cache

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store/internal/clienttls"
	redisv9 "github.com/redis/go-redis/v9"
)

type Redis struct {
	client *redisv9.Client
}

// clientLog takes what go-redis would print by itself, for example about each connection
// that fails. Whoever needs the cache reports its errors.
type clientLog struct{}

func (clientLog) Printf(ctx context.Context, format string, values ...any) {
	slog.DebugContext(ctx, "redis client", "message", fmt.Sprintf(format, values...))
}

func init() { redisv9.SetLogger(clientLog{}) }

// TLSOptions add a private authority, a client certificate or another server name to a
// connection whose URL begins with rediss://.
type TLSOptions = clienttls.Options

// setBoundedScript makes the value write, insertion-order update, and capacity
// eviction indivisible across all gateway replicas. The monotonically
// increasing score gives deterministic oldest-write eviction without relying
// on client clocks. Metadata lives at least as long as the newest member.
var setBoundedScript = redisv9.NewScript(`
local value_key = KEYS[1]
local index_key = KEYS[2]
local sequence_key = KEYS[3]
local value = ARGV[1]
local ttl_ms = tonumber(ARGV[2])
local max_entries = tonumber(ARGV[3])

if not max_entries or max_entries <= 0 then
  return redis.error_reply("max_entries must be positive")
end

local sequence = redis.call("INCR", sequence_key)
redis.call("ZADD", index_key, sequence, value_key)

local excess = redis.call("ZCARD", index_key) - max_entries
local retained = true
if excess > 0 then
  local evicted = redis.call("ZPOPMIN", index_key, excess)
  for i = 1, #evicted, 2 do
    if evicted[i] == value_key then
      retained = false
    end
    redis.call("DEL", evicted[i])
  end
end

if not retained then
  return redis.error_reply("new cache key selected for eviction")
end

-- Write the value only after every index operation that can fail. Redis Lua
-- scripts are atomic but do not roll back commands completed before a runtime
-- error; this order therefore fails closed if index metadata is corrupted.
if ttl_ms and ttl_ms > 0 then
  redis.call("SET", value_key, value, "PX", ttl_ms)
else
  redis.call("SET", value_key, value)
end

if ttl_ms and ttl_ms > 0 then
  local index_ttl = redis.call("PTTL", index_key)
  if index_ttl < ttl_ms then
    redis.call("PEXPIRE", index_key, ttl_ms)
  end
  local sequence_ttl = redis.call("PTTL", sequence_key)
  if sequence_ttl < ttl_ms then
    redis.call("PEXPIRE", sequence_key, ttl_ms)
  end
else
  redis.call("PERSIST", index_key)
  redis.call("PERSIST", sequence_key)
end

return redis.call("ZCARD", index_key)
`)

// incrementWithinScript compares and counts in one step, so that requests that arrive at
// the same time cannot all take the last place.
var incrementWithinScript = redisv9.NewScript(`
local count = tonumber(redis.call("GET", KEYS[1]) or "0")
if not count then
  return redis.error_reply("the value is not a counter")
end
if count >= tonumber(ARGV[1]) then
  return {count, 0}
end
count = redis.call("INCR", KEYS[1])
if tonumber(ARGV[2]) > 0 then
  redis.call("PEXPIRE", KEYS[1], ARGV[2])
else
  redis.call("PERSIST", KEYS[1])
end
return {count, 1}
`)

// callTimeout limits each step of a call: to connect, to write, and to read.
const callTimeout = time.Second

// NewRedis returns a client for the Valkey or Redis server behind url. It does not
// connect yet.
func NewRedis(url string, tls TLSOptions) (*Redis, error) {
	options, err := redisv9.ParseURL(url)
	if err != nil {
		// Parser errors may quote the URL, whose userinfo contains the cache
		// password. Keep startup diagnostics useful without reflecting secrets.
		return nil, errors.New("redis URL is invalid")
	}
	switch {
	case options.TLSConfig != nil:
		if err := tls.Apply(options.TLSConfig); err != nil {
			return nil, fmt.Errorf("redis TLS: %w", err)
		}
	case tls != TLSOptions{}:
		return nil, errors.New("redis TLS options require a rediss:// URL")
	}
	limitWaiting(options)
	return &Redis{client: redisv9.NewClient(options)}, nil
}

// limitWaiting keeps a server that hangs or is down from holding up requests.
// They can do without the cache. The values of the connection URL come first.
func limitWaiting(options *redisv9.Options) {
	options.ContextTimeoutEnabled = true
	options.DialTimeout = cmp.Or(options.DialTimeout, callTimeout)
	options.ReadTimeout = cmp.Or(options.ReadTimeout, callTimeout)
	options.WriteTimeout = cmp.Or(options.WriteTimeout, callTimeout)
	options.MaxRetries = cmp.Or(options.MaxRetries, 1)
	options.DialerRetries = 1
}

func (r *Redis) Get(ctx context.Context, key string) (string, bool, error) {
	value, err := r.client.Get(ctx, key).Result()
	if err == nil {
		return value, true, nil
	}
	if err == redisv9.Nil {
		return "", false, nil
	}
	return "", false, fmt.Errorf("redis get %q: %w", key, err)
}

func (r *Redis) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	if err := r.client.Set(ctx, key, value, ttl).Err(); err != nil {
		return fmt.Errorf("redis set %q: %w", key, err)
	}
	return nil
}

func (r *Redis) SetBounded(ctx context.Context, namespace, key, value string, ttl time.Duration, maxEntries int) error {
	if namespace == "" {
		return fmt.Errorf("bounded cache namespace is required")
	}
	if key == "" {
		return fmt.Errorf("bounded cache key is required")
	}
	if maxEntries <= 0 {
		return fmt.Errorf("bounded cache max entries must be positive")
	}

	indexKey, sequenceKey := redisBoundedMetadataKeys(namespace)
	if _, err := setBoundedScript.Run(
		ctx,
		r.client,
		[]string{key, indexKey, sequenceKey},
		value,
		redisTTLMilliseconds(ttl),
		maxEntries,
	).Result(); err != nil {
		return fmt.Errorf("redis bounded set %q: %w", key, err)
	}
	return nil
}

func (r *Redis) IncrementWithin(ctx context.Context, key string, limit int64, ttl time.Duration) (int64, bool, error) {
	result, err := incrementWithinScript.Run(ctx, r.client, []string{key}, limit, redisTTLMilliseconds(ttl)).Int64Slice()
	if err != nil {
		return 0, false, fmt.Errorf("redis increment %q: %w", key, err)
	}
	if len(result) != 2 {
		return 0, false, fmt.Errorf("redis increment %q: unexpected answer %v", key, result)
	}
	return result[0], result[1] == 1, nil
}

func (r *Redis) Ping(ctx context.Context) error {
	if err := r.client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis ping: %w", err)
	}
	return nil
}

func (r *Redis) Close() error {
	return r.client.Close()
}

func redisBoundedMetadataKeys(namespace string) (string, string) {
	sum := sha256.Sum256([]byte(namespace))
	tag := hex.EncodeToString(sum[:])
	prefix := "polaris:cache:bounded:{" + tag + "}:"
	return prefix + "members", prefix + "sequence"
}

func redisTTLMilliseconds(ttl time.Duration) int64 {
	if ttl <= 0 {
		return 0
	}
	milliseconds := ttl / time.Millisecond
	if ttl%time.Millisecond != 0 {
		milliseconds++
	}
	if milliseconds < 1 {
		return 1
	}
	return int64(milliseconds)
}
