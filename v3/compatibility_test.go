package otelutil_test

import (
	"context"
	"testing"
	"time"

	otelutil "github.com/erajayatech/go-opentelemetry/v3"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
)

// The beta.1 call shapes and aliases still compile. SetupGORMTracing's return
// type intentionally changed in beta.2: typed void adapters must be updated.
var (
	_ func(context.Context) (*sdktrace.TracerProvider, error)                     = otelutil.NewTracerProvider
	_ func(trace.Span, time.Duration, bool)                                       = otelutil.RecordRedisSuccess
	_ func(trace.Span, error)                                                     = otelutil.RecordRedisError
	_ func(trace.Span, string, string)                                            = otelutil.AddBusinessAttribute
	_ func(trace.Span, string, map[string]interface{})                            = otelutil.AddBusinessEvent
	_ func(trace.Span, string, error)                                             = otelutil.RecordBusinessError
	_ func(context.Context) (context.Context, trace.Span)                         = otelutil.RecordSpan
	_ func(context.Context, ...string) (context.Context, trace.Span)              = otelutil.NewSpan
	_ func(context.Context, string, string, string) (context.Context, trace.Span) = otelutil.TraceHTTPRequest
	_ func(trace.Span, int, time.Duration)                                        = otelutil.RecordHTTPSuccess
	_ func(trace.Span, error)                                                     = otelutil.RecordHTTPError
	_ func(context.Context, string, string, int) (context.Context, trace.Span)    = otelutil.TraceRedisOperation
	_ func(*gorm.DB, string, string) error                                        = otelutil.SetupGORMTracing
)

func TestBeta1ConsumerCallShapes(t *testing.T) {
	t.Setenv("OTEL_EXPORTER", "")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "")
	t.Setenv("OTEL_SAMPLE_RATE", "0")
	// No global provider installation needed to compile/exercise legacy helpers.
	ctx, span := otelutil.RecordSpan(context.Background())
	defer span.End()
	_, child := otelutil.NewSpan(ctx, "consumer")
	child.End()
	db, err := gorm.Open(nil, &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	otelutil.SetupGORMTracing(db, "postgresql", "test") //nolint:errcheck // Intentionally exercise the legacy statement form.
}
