package otelutil

import (
	"context"
	"runtime"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

// RecordSpan starts a new span named after the direct caller function.
// Accepts both context.Context and *gin.Context.
func RecordSpan(ctx context.Context) (context.Context, trace.Span) {
	name := callerName(2)
	if c, ok := ctx.(*gin.Context); ok {
		return otel.Tracer("").Start(c.Request.Context(), name)
	}
	return otel.Tracer("").Start(ctx, name)
}

// NewSpan starts a span with an explicit name (first arg) or falls back to the
// caller name when no args are provided.
func NewSpan(ctx context.Context, args ...string) (context.Context, trace.Span) {
	name := callerName(2)
	if len(args) > 0 && args[0] != "" {
		name = args[0]
	}
	return otel.Tracer("").Start(ctx, name)
}

// callerName returns the fully-qualified function name skip frames above this call.
func callerName(skip int) string {
	pc, _, _, ok := runtime.Caller(skip)
	if !ok {
		return "unknown"
	}
	fn := runtime.FuncForPC(pc)
	if fn == nil {
		return "unknown"
	}
	return fn.Name()
}
