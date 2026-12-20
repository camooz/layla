package telemetry

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const meterName = "github.com/gustavo/layla"

// Metrics holds the service's metric instruments.
type Metrics struct {
	requests  metric.Int64Counter
	duration  metric.Float64Histogram
	decisions metric.Int64Counter
}

// NewMetrics creates instruments on the global meter provider.
func NewMetrics() (*Metrics, error) {
	meter := otel.Meter(meterName)

	requests, err := meter.Int64Counter(
		"layla.grpc.requests",
		metric.WithDescription("Total gRPC requests handled"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create requests counter: %w", err)
	}
	duration, err := meter.Float64Histogram(
		"layla.grpc.request.duration",
		metric.WithDescription("gRPC request duration"),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, fmt.Errorf("create duration histogram: %w", err)
	}
	decisions, err := meter.Int64Counter(
		"layla.limiter.decisions",
		metric.WithDescription("Rate-limit decisions by outcome"),
		metric.WithUnit("{decision}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create decisions counter: %w", err)
	}

	return &Metrics{
		requests:  requests,
		duration:  duration,
		decisions: decisions,
	}, nil
}

// RecordRequest records a completed gRPC call.
func (m *Metrics) RecordRequest(ctx context.Context, method, code string, elapsed time.Duration) {
	if m == nil {
		return
	}
	attrs := metric.WithAttributes(
		attribute.String("rpc.method", method),
		attribute.String("rpc.grpc.status_code", code),
	)
	m.requests.Add(ctx, 1, attrs)
	m.duration.Record(ctx, elapsed.Seconds(), attrs)
}

// RecordDecision records a rate-limit decision.
func (m *Metrics) RecordDecision(ctx context.Context, allowed, degraded bool, route, tenant string) {
	if m == nil {
		return
	}
	outcome := "deny"
	if allowed {
		outcome = "allow"
	}
	m.decisions.Add(ctx, 1, metric.WithAttributes(
		attribute.String("decision", outcome),
		attribute.Bool("degraded", degraded),
		attribute.String("route", route),
		attribute.String("tenant", tenant),
	))
}
