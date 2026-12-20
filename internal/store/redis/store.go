// Package redis implements the limiter.Store contract with atomic Redis Lua execution.
package redis

import (
	"context"
	"errors"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gustavo/ratel/internal/limiter"
)

// Config controls the Redis client.
type Config struct {
	Addr         string
	Password     string
	DB           int
	DialTimeout  time.Duration
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
	PoolSize     int
	KeyPrefix    string
}

// Store executes the token-bucket script against Redis.
type Store struct {
	client *goredis.Client
	script *goredis.Script
	prefix string
}

// New creates a Store. The script is sent to Redis with EVALSHA on first use;
// go-redis transparently loads it and retries when Redis returns NOSCRIPT.
func New(cfg Config, script string) (*Store, error) {
	if cfg.Addr == "" {
		return nil, errors.New("redis: addr is required")
	}
	if script == "" {
		return nil, errors.New("redis: token bucket script is required")
	}
	if cfg.KeyPrefix == "" {
		return nil, errors.New("redis: key prefix is required")
	}

	client := goredis.NewClient(&goredis.Options{
		Addr:                  cfg.Addr,
		Password:              cfg.Password,
		DB:                    cfg.DB,
		DialTimeout:           cfg.DialTimeout,
		ReadTimeout:           cfg.ReadTimeout,
		WriteTimeout:          cfg.WriteTimeout,
		PoolSize:              cfg.PoolSize,
		ContextTimeoutEnabled: true,
		ClientName:            "ratel",
	})

	return &Store{
		client: client,
		script: goredis.NewScript(script),
		prefix: cfg.KeyPrefix,
	}, nil
}

// Take atomically refills and consumes cost tokens.
func (s *Store) Take(ctx context.Context, key string, policy limiter.Policy, cost int64) (limiter.State, error) {
	if key == "" {
		return limiter.State{}, errors.New("redis: key is required")
	}
	if policy.RatePerSecond <= 0 {
		return limiter.State{}, errors.New("redis: rate_per_second must be positive")
	}
	if policy.Burst <= 0 {
		return limiter.State{}, errors.New("redis: burst must be positive")
	}
	if cost <= 0 {
		return limiter.State{}, errors.New("redis: cost must be positive")
	}
	ttlMS := policy.KeyTTL.Milliseconds()
	if ttlMS <= 0 {
		return limiter.State{}, errors.New("redis: key_ttl must be at least 1ms")
	}

	result, err := s.script.Run(
		ctx,
		s.client,
		[]string{s.prefix + key},
		policy.RatePerSecond,
		policy.Burst,
		cost,
		ttlMS,
	).Int64Slice()
	if err != nil {
		return limiter.State{}, fmt.Errorf("redis: evaluate token bucket: %w", err)
	}
	if len(result) != 5 {
		return limiter.State{}, fmt.Errorf("redis: token bucket returned %d values, want 5", len(result))
	}

	return limiter.State{
		Allowed:    result[0] == 1,
		Remaining:  result[1],
		RetryAfter: time.Duration(result[2]) * time.Millisecond,
		ResetAfter: time.Duration(result[3]) * time.Millisecond,
		Limit:      result[4],
	}, nil
}

// Ping checks Redis connectivity.
func (s *Store) Ping(ctx context.Context) error {
	return s.client.Ping(ctx).Err()
}

// Close releases Redis connections.
func (s *Store) Close() error {
	return s.client.Close()
}
