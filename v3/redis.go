package otelutil

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	redisOperationKey = attribute.Key("redis.operation")
	redisKeyKey       = attribute.Key("redis.key")
	redisDBKey        = attribute.Key("redis.db_index")
	redisDurationKey  = attribute.Key("redis.duration_ms")
	redisSuccessKey   = attribute.Key("redis.success")
	redisErrorKey     = attribute.Key("redis.error")
	redisFoundKey     = attribute.Key("redis.found")
)

// TraceRedisOperation starts a span for a Redis operation.
func TraceRedisOperation(ctx context.Context, operation, key string, dbIndex int) (context.Context, trace.Span) {
	return otel.Tracer("redis").Start(ctx, "Redis "+operation,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			redisOperationKey.String(operation),
			redisKeyKey.String(key),
			redisDBKey.Int(dbIndex),
		),
	)
}

// RecordRedisSuccess records a successful Redis operation.
func RecordRedisSuccess(span trace.Span, duration time.Duration, found bool) {
	span.SetAttributes(
		redisSuccessKey.Bool(true),
		redisDurationKey.Int64(duration.Milliseconds()),
		redisFoundKey.Bool(found),
	)
	span.SetStatus(codes.Ok, "")
}

// RecordRedisError records a failed Redis operation.
func RecordRedisError(span trace.Span, err error) {
	span.SetAttributes(
		redisSuccessKey.Bool(false),
		redisErrorKey.String(err.Error()),
	)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}
