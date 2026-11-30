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
	httpMethodKey   = attribute.Key("http.method")
	httpURLKey      = attribute.Key("http.url")
	httpStatusKey   = attribute.Key("http.status_code")
	httpServiceKey  = attribute.Key("http.service_name")
	httpDurationKey = attribute.Key("http.duration_ms")
	httpErrorKey    = attribute.Key("http.error")
)

// TraceHTTPRequest starts a span for an outbound HTTP request.
func TraceHTTPRequest(ctx context.Context, serviceName, method, url string) (context.Context, trace.Span) {
	ctx, span := otel.Tracer("http-client").Start(ctx, "HTTP "+method,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			httpMethodKey.String(method),
			httpURLKey.String(url),
			httpServiceKey.String(serviceName),
		),
	)

	return ctx, span
}

// RecordHTTPSuccess records a successful HTTP response.
func RecordHTTPSuccess(span trace.Span, statusCode int, duration time.Duration) {
	span.SetAttributes(
		httpStatusKey.Int(statusCode),
		httpDurationKey.Int64(duration.Milliseconds()),
	)
	span.SetStatus(codes.Ok, "")
}

// RecordHTTPError records a failed HTTP request.
func RecordHTTPError(span trace.Span, err error) {
	span.SetAttributes(httpErrorKey.String(err.Error()))
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

// AddBusinessAttribute adds a string attribute to a span.
func AddBusinessAttribute(span trace.Span, key, value string) {
	span.SetAttributes(attribute.String(key, value))
}

// AddBusinessEvent adds an event with mixed-type data to a span.
func AddBusinessEvent(span trace.Span, name string, data map[string]interface{}) {
	attrs := make([]attribute.KeyValue, 0, len(data))
	for k, v := range data {
		switch val := v.(type) {
		case string:
			attrs = append(attrs, attribute.String(k, val))
		case int:
			attrs = append(attrs, attribute.Int64(k, int64(val)))
		case int64:
			attrs = append(attrs, attribute.Int64(k, val))
		case float64:
			attrs = append(attrs, attribute.Float64(k, val))
		case bool:
			attrs = append(attrs, attribute.Bool(k, val))
		}
	}
	span.AddEvent(name, trace.WithAttributes(attrs...))
}

// RecordBusinessError records a business-level error with a descriptive type.
func RecordBusinessError(span trace.Span, errorType string, err error) {
	span.SetAttributes(
		attribute.String("business.error", errorType),
		attribute.String("error.message", err.Error()),
	)
	span.RecordError(err)
	span.SetStatus(codes.Error, "business error: "+errorType)
}
