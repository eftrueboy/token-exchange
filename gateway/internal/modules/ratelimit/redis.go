package ratelimit

import (
	"context"
	"fmt"
	"strings"
	"time"

	contractratelimit "token-exchange/gateway/internal/contracts/ratelimit"

	"github.com/redis/go-redis/v9"
)

const (
	defaultWindow    = 60 * time.Second
	defaultLimit     = 60
	defaultKeyPrefix = "rl:m1:rpm:key"
)

type Config struct {
	Window    time.Duration
	Limit     int
	KeyPrefix string
}

type RedisLimiter struct {
	client    redis.Cmdable
	windowMs  int64
	limit     int64
	keyPrefix string
	script    *redis.Script
}

var _ contractratelimit.Limiter = (*RedisLimiter)(nil)

func NewRedisLimiter(client redis.Cmdable, cfg Config) (*RedisLimiter, error) {
	if client == nil {
		return nil, fmt.Errorf("redis client is required")
	}
	if cfg.Window <= 0 {
		cfg.Window = defaultWindow
	}
	if cfg.Limit <= 0 {
		cfg.Limit = defaultLimit
	}
	cfg.KeyPrefix = strings.TrimSpace(cfg.KeyPrefix)
	if cfg.KeyPrefix == "" {
		cfg.KeyPrefix = defaultKeyPrefix
	}
	windowMs := cfg.Window.Milliseconds()
	if windowMs <= 0 {
		return nil, fmt.Errorf("rate limit window must be at least 1ms")
	}
	return &RedisLimiter{
		client:    client,
		windowMs:  windowMs,
		limit:     int64(cfg.Limit),
		keyPrefix: cfg.KeyPrefix,
		script:    redis.NewScript(slidingWindowLua),
	}, nil
}

func (l *RedisLimiter) Allow(ctx context.Context, subject string) (contractratelimit.Decision, error) {
	return l.run(ctx, subject, 0)
}

// allowAt is only used by tests to make window-boundary assertions deterministic.
func (l *RedisLimiter) allowAt(ctx context.Context, subject string, nowMs int64) (contractratelimit.Decision, error) {
	return l.run(ctx, subject, nowMs)
}

func (l *RedisLimiter) run(ctx context.Context, subject string, nowMs int64) (contractratelimit.Decision, error) {
	if strings.TrimSpace(subject) == "" {
		return contractratelimit.Decision{}, fmt.Errorf("rate limit subject is required")
	}
	prefix := l.keyPrefix + ":" + subject
	result, err := l.script.Run(ctx, l.client, []string{}, l.windowMs, l.limit, prefix, nowMs).Int64Slice()
	if err != nil {
		return contractratelimit.Decision{}, fmt.Errorf("redis rate limit check: %w", err)
	}
	if len(result) != 2 {
		return contractratelimit.Decision{}, fmt.Errorf("redis rate limit script returned %d values, want 2", len(result))
	}
	if result[0] == 1 {
		return contractratelimit.Decision{Allowed: true}, nil
	}
	retry := result[1]
	if retry < 1 {
		retry = 1
	}
	return contractratelimit.Decision{
		Allowed:    false,
		RetryAfter: time.Duration(retry) * time.Millisecond,
	}, nil
}

const slidingWindowLua = `
local window = tonumber(ARGV[1])
local limit = tonumber(ARGV[2])
local prefix = ARGV[3]

local now
if ARGV[4] and tonumber(ARGV[4]) > 0 then
  now = tonumber(ARGV[4])
else
  local timeParts = redis.call('TIME')
  now = tonumber(timeParts[1]) * 1000 + math.floor(tonumber(timeParts[2]) / 1000)
end
local currentStart = math.floor(now / window) * window
local previousStart = currentStart - window
local currentKey = prefix .. ':' .. currentStart
local previousKey = prefix .. ':' .. previousStart

local previous = tonumber(redis.call('GET', previousKey) or '0')
local current = tonumber(redis.call('GET', currentKey) or '0')
local elapsed = now - currentStart
local weighted = previous * (window - elapsed) / window + current

if weighted >= limit then
  local retry = window - elapsed
  if previous > 0 then
    local decay = math.ceil((weighted - limit + 1) * window / previous)
    if elapsed + decay < window then
      retry = decay
    end
  end
  if current >= limit then
    local nextDecay = math.ceil((current - limit + 1) * window / current)
    retry = (window - elapsed) + nextDecay
  end
  if retry < 1 then
    retry = 1
  end
  return {0, retry}
end

redis.call('INCR', currentKey)
redis.call('PEXPIRE', currentKey, window * 2)
return {1, 0}
`
