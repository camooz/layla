// Package server implements the gRPC RateLimiter service and its interceptors.
package server

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	laylav1 "github.com/gustavo/layla/api/proto/v1"
	"github.com/gustavo/layla/internal/limiter"
	"github.com/gustavo/layla/internal/telemetry"
)

const (
	maxKeyLength      = 512
	maxSelectorLength = 256
)

// Service implements laylav1.RateLimiterServer.
type Service struct {
	laylav1.UnimplementedRateLimiterServer

	limiter *limiter.Limiter
	logger  *slog.Logger
	metrics *telemetry.Metrics
	tracer  trace.Tracer
}

// New creates a RateLimiter service.
func New(rateLimiter *limiter.Limiter, logger *slog.Logger, metrics *telemetry.Metrics) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		limiter: rateLimiter,
		logger:  logger,
		metrics: metrics,
		tracer:  otel.Tracer("github.com/gustavo/layla/server"),
	}
}

// Allow evaluates one token-bucket request.
func (s *Service) Allow(ctx context.Context, req *laylav1.AllowRequest) (*laylav1.AllowResponse, error) {
	ctx, span := s.tracer.Start(ctx, "layla.v1.RateLimiter/Allow")
	defer span.End()

	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}

	key := strings.TrimSpace(req.GetKey())
	if key == "" {
		return nil, status.Error(codes.InvalidArgument, "key is required")
	}
	if len(key) > maxKeyLength {
		return nil, status.Errorf(codes.InvalidArgument, "key must be at most %d bytes", maxKeyLength)
	}

	route := req.GetRoute()
	tenant := req.GetTenant()
	if len(route) > maxSelectorLength {
		return nil, status.Errorf(codes.InvalidArgument, "route must be at most %d bytes", maxSelectorLength)
	}
	if len(tenant) > maxSelectorLength {
		return nil, status.Errorf(codes.InvalidArgument, "tenant must be at most %d bytes", maxSelectorLength)
	}

	cost := req.GetCost()
	if cost == 0 {
		cost = 1
	}
	if cost < 0 {
		return nil, status.Error(codes.InvalidArgument, "cost must not be negative")
	}

	span.SetAttributes(
		attribute.String("layla.route", route),
		attribute.String("layla.tenant", tenant),
		attribute.Int64("layla.cost", cost),
	)

	decision, err := s.limiter.Allow(ctx, key, route, tenant, cost)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			span.RecordError(err)
			span.SetStatus(otelcodes.Error, err.Error())
			return nil, status.FromContextError(err).Err()
		}
		s.logger.ErrorContext(ctx, "rate limit decision failed", "error", err, "route", route, "tenant", tenant)
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, "rate limit decision failed")
		return nil, status.Error(codes.Internal, "rate limit decision failed")
	}

	span.SetAttributes(
		attribute.Bool("layla.allowed", decision.Allowed),
		attribute.Bool("layla.degraded", decision.Degraded),
	)
	s.metrics.RecordDecision(ctx, decision.Allowed, decision.Degraded, route, tenant)

	return &laylav1.AllowResponse{
		Allowed:      decision.Allowed,
		Remaining:    decision.Remaining,
		Limit:        decision.Limit,
		RetryAfterMs: millis(decision.RetryAfter),
		ResetAfterMs: millis(decision.ResetAfter),
		Degraded:     decision.Degraded,
	}, nil
}

func millis(duration time.Duration) int64 {
	if duration <= 0 {
		return 0
	}
	return int64((duration + time.Millisecond - 1) / time.Millisecond)
}
