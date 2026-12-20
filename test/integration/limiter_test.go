//go:build integration

package integration_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/gustavo/layla/internal/limiter"
	redisstore "github.com/gustavo/layla/internal/store/redis"
)

func TestTokenBucketAgainstRedis(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "redis:7-alpine",
			ExposedPorts: []string{"6379/tcp"},
			WaitingFor:   wait.ForListeningPort("6379/tcp").WithStartupTimeout(60 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start redis container: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		if err := container.Terminate(cleanupCtx); err != nil {
			t.Logf("terminate redis container: %v", err)
		}
	})

	host, err := container.Host(ctx)
	if err != nil {
		t.Fatalf("container host: %v", err)
	}
	port, err := container.MappedPort(ctx, "6379/tcp")
	if err != nil {
		t.Fatalf("container port: %v", err)
	}

	store, err := redisstore.New(redisstore.Config{
		Addr:         net.JoinHostPort(host, port.Port()),
		DialTimeout:  2 * time.Second,
		ReadTimeout:  500 * time.Millisecond,
		WriteTimeout: 500 * time.Millisecond,
		PoolSize:     4,
		KeyPrefix:    "layla-test:",
	}, limiter.TokenBucketScript)
	if err != nil {
		t.Fatalf("redisstore.New: %v", err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})

	if err := store.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	policy := limiter.Policy{
		RatePerSecond: 100,
		Burst:         2,
		KeyTTL:        time.Minute,
	}
	rateLimiter, err := limiter.New(
		store,
		limiter.NewResolver(policy, nil, nil),
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	if err != nil {
		t.Fatalf("limiter.New: %v", err)
	}

	for i := 0; i < 2; i++ {
		decision, err := rateLimiter.Allow(ctx, "bucket", "", "", 1)
		if err != nil {
			t.Fatalf("Allow #%d: %v", i+1, err)
		}
		if !decision.Allowed || decision.Degraded {
			t.Fatalf("Allow #%d = %+v, want allowed non-degraded", i+1, decision)
		}
	}

	decision, err := rateLimiter.Allow(ctx, "bucket", "", "", 1)
	if err != nil {
		t.Fatalf("Allow denied: %v", err)
	}
	if decision.Allowed || decision.Degraded {
		t.Fatalf("third Allow = %+v, want denied non-degraded", decision)
	}
	if decision.RetryAfter <= 0 {
		t.Fatalf("RetryAfter = %v, want positive", decision.RetryAfter)
	}

	// 100 tokens/s refills the two-token burst within 20ms; 100ms gives CI slack.
	time.Sleep(100 * time.Millisecond)
	decision, err = rateLimiter.Allow(ctx, "bucket", "", "", 1)
	if err != nil {
		t.Fatalf("Allow after refill: %v", err)
	}
	if !decision.Allowed {
		t.Fatalf("Allow after refill = %+v, want allowed", decision)
	}
}
