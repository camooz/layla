package limiter

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

type fakeStore struct {
	state  State
	err    error
	calls  int
	key    string
	policy Policy
	cost   int64
}

func (f *fakeStore) Take(_ context.Context, key string, policy Policy, cost int64) (State, error) {
	f.calls++
	f.key = key
	f.policy = policy
	f.cost = cost
	return f.state, f.err
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func testPolicy() Policy {
	return Policy{
		RatePerSecond: 10,
		Burst:         10,
		FailOpen:      false,
		KeyTTL:        time.Minute,
	}
}

func TestAllowSuccess(t *testing.T) {
	store := &fakeStore{state: State{
		Allowed:    true,
		Remaining:  4,
		Limit:      10,
		ResetAfter: 2 * time.Second,
	}}
	limiter, err := New(store, NewResolver(testPolicy(), nil, nil), testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	decision, err := limiter.Allow(context.Background(), "bucket", "GET /x", "acme", 3)
	if err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if !decision.Allowed || decision.Remaining != 4 || decision.Degraded {
		t.Fatalf("decision = %+v, want allowed non-degraded with remaining 4", decision)
	}
	if store.calls != 1 || store.key != "bucket" || store.cost != 3 {
		t.Fatalf("store call = %+v, want key bucket cost 3", store)
	}
}

func TestAllowDeniedJittersRetryAfter(t *testing.T) {
	store := &fakeStore{state: State{Allowed: false, RetryAfter: 100 * time.Millisecond}}
	limiter, err := New(store, NewResolver(testPolicy(), nil, nil), testLogger(), WithJitter(func(d time.Duration) time.Duration {
		return d + 10*time.Millisecond
	}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	decision, err := limiter.Allow(context.Background(), "bucket", "", "", 1)
	if err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if decision.Allowed {
		t.Fatal("decision.Allowed = true, want false")
	}
	if decision.RetryAfter != 110*time.Millisecond {
		t.Fatalf("RetryAfter = %v, want 110ms", decision.RetryAfter)
	}
}

func TestAllowFailOpenOnStoreError(t *testing.T) {
	policy := testPolicy()
	policy.FailOpen = true
	store := &fakeStore{err: errors.New("redis down")}
	limiter, err := New(store, NewResolver(policy, nil, nil), testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	decision, err := limiter.Allow(context.Background(), "bucket", "", "", 1)
	if err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if !decision.Allowed || !decision.Degraded || decision.Limit != policy.Burst {
		t.Fatalf("decision = %+v, want allowed degraded limit %d", decision, policy.Burst)
	}
	if decision.RetryAfter != 0 {
		t.Fatalf("RetryAfter = %v, want 0", decision.RetryAfter)
	}
}

func TestAllowFailClosedOnStoreError(t *testing.T) {
	store := &fakeStore{err: errors.New("redis down")}
	limiter, err := New(store, NewResolver(testPolicy(), nil, nil), testLogger(), WithJitter(func(d time.Duration) time.Duration {
		return d
	}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	decision, err := limiter.Allow(context.Background(), "bucket", "", "", 1)
	if err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if decision.Allowed || !decision.Degraded {
		t.Fatalf("decision = %+v, want denied degraded", decision)
	}
	if decision.RetryAfter != time.Second {
		t.Fatalf("RetryAfter = %v, want 1s", decision.RetryAfter)
	}
}

func TestAllowPropagatesCanceledContext(t *testing.T) {
	store := &fakeStore{err: errors.New("redis down")}
	limiter, err := New(store, NewResolver(testPolicy(), nil, nil), testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := limiter.Allow(ctx, "bucket", "", "", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("Allow() error = %v, want context.Canceled", err)
	}
}

func TestAllowRejectsInvalidInput(t *testing.T) {
	store := &fakeStore{state: State{Allowed: true}}
	limiter, err := New(store, NewResolver(testPolicy(), nil, nil), testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := limiter.Allow(context.Background(), "", "", "", 1); err == nil {
		t.Fatal("Allow() error = nil, want error for empty key")
	}
	if _, err := limiter.Allow(context.Background(), "bucket", "", "", 0); err == nil {
		t.Fatal("Allow() error = nil, want error for non-positive cost")
	}
	if store.calls != 0 {
		t.Fatalf("store calls = %d, want 0", store.calls)
	}
}

func TestResolverPrecedence(t *testing.T) {
	def := Policy{Burst: 1}
	tenantPolicy := Policy{Burst: 2}
	routePolicy := Policy{Burst: 3}
	resolver := NewResolver(def, map[string]Policy{"route": routePolicy}, map[string]Policy{"tenant": tenantPolicy})

	if got := resolver.Resolve("", ""); got.Burst != 1 {
		t.Fatalf("default burst = %d, want 1", got.Burst)
	}
	if got := resolver.Resolve("", "tenant"); got.Burst != 2 {
		t.Fatalf("tenant burst = %d, want 2", got.Burst)
	}
	if got := resolver.Resolve("route", ""); got.Burst != 3 {
		t.Fatalf("route burst = %d, want 3", got.Burst)
	}
	if got := resolver.Resolve("route", "tenant"); got.Burst != 3 {
		t.Fatalf("route+tenant burst = %d, want route override 3", got.Burst)
	}
}

func TestNewValidatesArguments(t *testing.T) {
	resolver := NewResolver(testPolicy(), nil, nil)
	if _, err := New(nil, resolver, testLogger()); err == nil {
		t.Fatal("New() error = nil, want error for nil store")
	}
	if _, err := New(&fakeStore{}, nil, testLogger()); err == nil {
		t.Fatal("New() error = nil, want error for nil resolver")
	}
}

func TestJitterDurationBounds(t *testing.T) {
	base := 100 * time.Millisecond
	for i := 0; i < 100; i++ {
		got := jitterDuration(base)
		if got < base || got > base+base/5 {
			t.Fatalf("jitterDuration(%v) = %v, want in [%v, %v]", base, got, base, base+base/5)
		}
	}
	if got := jitterDuration(0); got != 0 {
		t.Fatalf("jitterDuration(0) = %v, want 0", got)
	}
}
