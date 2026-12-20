package server

import (
	"context"
	"log/slog"
	"runtime/debug"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/gustavo/layla/internal/telemetry"
)

// LoggingInterceptor records method, status code, duration, and metrics.
// It should be the outermost interceptor so panics recovered by
// RecoveryInterceptor are logged with their final status.
func LoggingInterceptor(logger *slog.Logger, metrics *telemetry.Metrics) grpc.UnaryServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		start := time.Now()
		defer func() {
			elapsed := time.Since(start)
			code := status.Code(err)
			level := slog.LevelInfo
			switch code {
			case codes.OK:
			case codes.Internal, codes.Unavailable, codes.DeadlineExceeded:
				level = slog.LevelError
			default:
				level = slog.LevelWarn
			}
			logger.LogAttrs(ctx, level, "grpc request",
				slog.String("method", info.FullMethod),
				slog.String("code", code.String()),
				slog.Duration("duration", elapsed),
			)
			metrics.RecordRequest(ctx, info.FullMethod, code.String(), elapsed)
		}()
		return handler(ctx, req)
	}
}

// RecoveryInterceptor converts panics in handlers into Internal errors.
func RecoveryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				logger.ErrorContext(ctx, "panic in grpc handler",
					"panic", recovered,
					"method", info.FullMethod,
					"stack", string(debug.Stack()),
				)
				err = status.Error(codes.Internal, "internal server error")
			}
		}()
		return handler(ctx, req)
	}
}
