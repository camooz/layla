// Package limiter implements the token-bucket domain logic and policy resolution.
package limiter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"time"
)

// Policy describes a token bucket.
type Policy struct {
	RatePerSecond float64
	Burst         int64
	FailOpen      bool
	KeyTTL        time.Duration
}

// State is the outcome of an atomic bucket update.
type State struct {
	Allowed    bool
	Remaining  int64
	Limit      int64
	RetryAfter time.Duration
	ResetAfter time.Duration
}

// Decision is a State plus whether a degraded fallback produced it.
type Decision struct {
	State
	Degraded bool
}

// Store atomically consumes tokens from a bucket.
type Store interface {
	Take(ctx context.Context, key string, policy Policy, cost int64) (State, error)
}

// Resolver selects a policy for a route and tenant.
type Resolver struct {
	defaultPolicy Policy
	routes        map[string]Policy
	tenants       map[string]Policy
}

// NewResolver builds a resolver. Route policies take precedence over tenant policies.
func NewResolver(defaultPolicy Policy, routes, tenants map[string]Policy) *Resolver {
	return &Resolver{
		defaultPolicy: defaultPolicy,
		routes:        clonePolicies(routes),
		tenants:       clonePolicies(tenants),
	}
}

func clonePolicies(in map[string]Policy) map[string]Policy {
	out := make(map[string]Policy, len(in))
	for name, policy := range in {
		out[name] = policy
	}
	return out
}

// Resolve returns the effective policy for a route and tenant.
func (r *Resolver) Resolve(route, tenant string) Policy {
	policy := r.defaultPolicy
	if override, ok := r.tenants[tenant]; ok {
		policy = override
	}
	if override, ok := r.routes[route]; ok {
		policy = override
	}
	return policy
}

// Limiter coordinates policy resolution, Redis execution, and degraded fallback.
type Limiter struct {
	store    Store
	resolver *Resolver
	logger   *slog.Logger
	jitter   func(time.Duration) time.Duration
}

// Option customizes a Limiter.
type Option func(*Limiter)

// WithJitter replaces the retry-after jitter function, primarily for tests.
func WithJitter(jitter func(time.Duration) time.Duration) Option {
	return func(limiter *Limiter) {
		if jitter != nil {
			limiter.jitter = jitter
		}
	}
}

// New creates a Limiter.
func New(store Store, resolver *Resolver, logger *slog.Logger, options ...Option) (*Limiter, error) {
	if store == nil {
		return nil, errors.New("limiter: store is required")
	}
	if resolver == nil {
		return nil, errors.New("limiter: resolver is required")
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	limiter := &Limiter{
		store:    store,
		resolver: resolver,
		logger:   logger,
		jitter:   jitterDuration,
	}
	for _, option := range options {
		option(limiter)
	}
	return limiter, nil
}

// Allow consumes cost tokens for key. Redis failures are resolved by the
// effective policy's fail-open/fail-closed setting.
func (l *Limiter) Allow(ctx context.Context, key, route, tenant string, cost int64) (Decision, error) {
	if key == "" {
		return Decision{}, errors.New("limiter: key is required")
	}
	if cost <= 0 {
		return Decision{}, fmt.Errorf("limiter: cost must be positive, got %d", cost)
	}

	policy := l.resolver.Resolve(route, tenant)
	if err := validatePolicy(policy); err != nil {
		return Decision{}, err
	}

	state, err := l.store.Take(ctx, key, policy, cost)
	if err == nil {
		if !state.Allowed && state.RetryAfter <= 0 {
			state.RetryAfter = time.Millisecond
		}
		if !state.Allowed {
			state.RetryAfter = l.jitter(state.RetryAfter)
		}
		return Decision{State: state}, nil
	}

	// A canceled or expired request context is not a Redis outage. Propagate it
	// instead of allowing traffic after the caller has given up.
	if contextErr := ctx.Err(); contextErr != nil {
		return Decision{}, contextErr
	}

	l.logger.WarnContext(ctx, "rate limiter store unavailable",
		"error", err,
		"route", route,
		"tenant", tenant,
		"fail_open", policy.FailOpen,
	)

	decision := Decision{
		State: State{
			Allowed: policy.FailOpen,
			Limit:   policy.Burst,
		},
		Degraded: true,
	}
	if !policy.FailOpen {
		decision.RetryAfter = l.jitter(time.Second)
	}
	return decision, nil
}

func validatePolicy(policy Policy) error {
	if policy.RatePerSecond <= 0 {
		return errors.New("limiter: policy rate_per_second must be positive")
	}
	if policy.Burst <= 0 {
		return errors.New("limiter: policy burst must be positive")
	}
	if policy.KeyTTL <= 0 {
		return errors.New("limiter: policy key_ttl must be positive")
	}
	return nil
}

func jitterDuration(duration time.Duration) time.Duration {
	if duration <= 0 {
		return 0
	}
	maxJitter := int64(duration) / 5
	if maxJitter <= 0 {
		return duration
	}
	return duration + time.Duration(rand.Int64N(maxJitter+1))
}
