package server_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	ratelv1 "github.com/gustavo/ratel/api/proto/v1"
	"github.com/gustavo/ratel/internal/limiter"
	"github.com/gustavo/ratel/internal/server"
)

type stubStore struct {
	mu    sync.Mutex
	state limiter.State
	err   error
	calls int
	key   string
	cost  int64
}

func (s *stubStore) Take(_ context.Context, key string, _ limiter.Policy, cost int64) (limiter.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.key = key
	s.cost = cost
	return s.state, s.err
}

func (s *stubStore) snapshot() (calls int, key string, cost int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, s.key, s.cost
}

func startTestClient(t *testing.T, store limiter.Store, policy limiter.Policy) ratelv1.RateLimiterClient {
	t.Helper()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rateLimiter, err := limiter.New(store, limiter.NewResolver(policy, nil, nil), logger)
	if err != nil {
		t.Fatalf("limiter.New: %v", err)
	}

	listener := bufconn.Listen(1 << 20)
	grpcServer := grpc.NewServer(grpc.ChainUnaryInterceptor(
		server.LoggingInterceptor(logger, nil),
		server.RecoveryInterceptor(logger),
	))
	ratelv1.RegisterRateLimiterServer(grpcServer, server.New(rateLimiter, logger, nil))
	go func() {
		_ = grpcServer.Serve(listener)
	}()
	t.Cleanup(func() {
		grpcServer.Stop()
		_ = listener.Close()
	})

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
	})
	return ratelv1.NewRateLimiterClient(conn)
}

func TestAllowReturnsDecision(t *testing.T) {
	store := &stubStore{state: limiter.State{
		Allowed:    true,
		Remaining:  7,
		Limit:      10,
		ResetAfter: 1500 * time.Millisecond,
	}}
	client := startTestClient(t, store, limiter.Policy{
		RatePerSecond: 10,
		Burst:         10,
		KeyTTL:        time.Minute,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := client.Allow(ctx, &ratelv1.AllowRequest{Key: "bucket", Route: "r", Tenant: "t"})
	if err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if !resp.GetAllowed() || resp.GetRemaining() != 7 || resp.GetLimit() != 10 || resp.GetResetAfterMs() != 1500 {
		t.Fatalf("response = %+v, want allowed remaining 7 limit 10 reset 1500ms", resp)
	}
	if resp.GetDegraded() {
		t.Fatal("degraded = true, want false")
	}

	calls, key, cost := store.snapshot()
	if calls != 1 || key != "bucket" || cost != 1 {
		t.Fatalf("store call = calls %d key %q cost %d, want 1, bucket, 1", calls, key, cost)
	}
}

func TestAllowRejectsInvalidRequests(t *testing.T) {
	store := &stubStore{state: limiter.State{Allowed: true}}
	client := startTestClient(t, store, limiter.Policy{
		RatePerSecond: 10,
		Burst:         10,
		KeyTTL:        time.Minute,
	})

	tests := []struct {
		name string
		req  *ratelv1.AllowRequest
	}{
		{name: "empty key", req: &ratelv1.AllowRequest{}},
		{name: "negative cost", req: &ratelv1.AllowRequest{Key: "bucket", Cost: -1}},
		{name: "long key", req: &ratelv1.AllowRequest{Key: strings.Repeat("k", 513)}},
		{name: "long route", req: &ratelv1.AllowRequest{Key: "bucket", Route: strings.Repeat("r", 257)}},
		{name: "long tenant", req: &ratelv1.AllowRequest{Key: "bucket", Tenant: strings.Repeat("t", 257)}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := client.Allow(ctx, tt.req)
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("Allow() code = %v, want InvalidArgument (err=%v)", status.Code(err), err)
			}
		})
	}

	calls, _, _ := store.snapshot()
	if calls != 0 {
		t.Fatalf("store calls = %d, want 0 for invalid requests", calls)
	}
}

func TestAllowFailOpenFallback(t *testing.T) {
	store := &stubStore{err: errors.New("redis down")}
	client := startTestClient(t, store, limiter.Policy{
		RatePerSecond: 10,
		Burst:         10,
		FailOpen:      true,
		KeyTTL:        time.Minute,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := client.Allow(ctx, &ratelv1.AllowRequest{Key: "bucket"})
	if err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if !resp.GetAllowed() || !resp.GetDegraded() {
		t.Fatalf("response = %+v, want allowed degraded", resp)
	}
	if resp.GetLimit() != 10 {
		t.Fatalf("limit = %d, want 10", resp.GetLimit())
	}
}

func TestAllowFailClosedFallback(t *testing.T) {
	store := &stubStore{err: errors.New("redis down")}
	client := startTestClient(t, store, limiter.Policy{
		RatePerSecond: 10,
		Burst:         10,
		KeyTTL:        time.Minute,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := client.Allow(ctx, &ratelv1.AllowRequest{Key: "bucket"})
	if err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if resp.GetAllowed() || !resp.GetDegraded() {
		t.Fatalf("response = %+v, want denied degraded", resp)
	}
	if resp.GetRetryAfterMs() < 1000 {
		t.Fatalf("retry_after_ms = %d, want at least 1000", resp.GetRetryAfterMs())
	}
}
