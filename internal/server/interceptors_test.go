package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRecoveryInterceptor(t *testing.T) {
	interceptor := RecoveryInterceptor(slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, err := interceptor(
		context.Background(),
		nil,
		&grpc.UnaryServerInfo{FullMethod: "/layla.v1.RateLimiter/Allow"},
		func(context.Context, any) (any, error) {
			panic("boom")
		},
	)
	if status.Code(err) != codes.Internal {
		t.Fatalf("code = %v, want Internal (err=%v)", status.Code(err), err)
	}
}

func TestLoggingInterceptorPassesThrough(t *testing.T) {
	interceptor := LoggingInterceptor(slog.New(slog.NewTextHandler(io.Discard, nil)), nil)

	resp, err := interceptor(
		context.Background(),
		"request",
		&grpc.UnaryServerInfo{FullMethod: "/layla.v1.RateLimiter/Allow"},
		func(context.Context, any) (any, error) {
			return "response", nil
		},
	)
	if err != nil {
		t.Fatalf("interceptor error = %v, want nil", err)
	}
	if resp != "response" {
		t.Fatalf("response = %v, want response", resp)
	}

	if _, err := interceptor(
		context.Background(),
		"request",
		&grpc.UnaryServerInfo{FullMethod: "/layla.v1.RateLimiter/Allow"},
		func(context.Context, any) (any, error) {
			return nil, errors.New("handler failed")
		},
	); err == nil {
		t.Fatal("interceptor error = nil, want handler error")
	}
}
