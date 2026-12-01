package otelutil

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.25.0"
)

// NewTracerProvider sets up the global OpenTelemetry TracerProvider.
// Invalid exporter configuration warns through the standard log package and
// disables export; invalid sampling warns and defaults to 1. Configuration does
// not fail startup. No configuration values are included in these warnings.
//
// Exporter is selected via OTEL_EXPORTER: "jaeger" | "datadog" | "" (disabled).
//
// gRPC uses TLS by default, including private host:port endpoints.
// Plain-text gRPC requires OTEL_EXPORTER_OTLP_INSECURE=true explicitly.
// HTTP uses TLS unless the endpoint starts with http://.
//
// Set OTEL_EXPORTER_OTLP_INSECURE=true to force-disable TLS (private endpoints).
// For HTTP exporter (Datadog), prefix the endpoint with "https://" to enable TLS.
//
// Full env var reference:
//
//	OTEL_EXPORTER                  jaeger | datadog | <empty>
//	OTEL_EXPORTER_OTLP_ENDPOINT    host:port  (gRPC) or http(s)://host:port (HTTP)
//	OTEL_EXPORTER_OTLP_INSECURE    true → skip TLS; false/unset → use TLS (gRPC only)
//	OTEL_EXPORTER_OTLP_PROTOCOL    http/protobuf or grpc/empty (Datadog)
//	DD_API_KEY                     Datadog API key sent as DD-API-KEY header
func NewTracerProvider(ctx context.Context) (*sdktrace.TracerProvider, error) {
	res, err := buildResource(ctx)
	if err != nil {
		return nil, fmt.Errorf("otelutil: build resource: %w", err)
	}

	exporter, err := buildExporter(ctx)
	if err != nil {
		// Configuration/telemetry must not prevent business startup. Do not
		// print SDK errors: they can include endpoints or credentials.
		if configErr := validateExporterConfig(); configErr != nil {
			log.Printf("otelutil: warning: %v; export disabled; application continues", configErr)
		} else {
			log.Printf("otelutil: warning: exporter initialization failed; export disabled; application continues")
		}
		exporter = nil
	}

	opts := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(buildSampler()),
	}
	if exporter != nil {
		opts = append(opts, sdktrace.WithBatcher(exporter))
	}

	tp := sdktrace.NewTracerProvider(opts...)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	return tp, nil
}

func buildResource(ctx context.Context) (*resource.Resource, error) {
	return resource.New(
		ctx,
		resource.WithAttributes(
			semconv.ServiceNameKey.String(os.Getenv("APP_NAME")),
			semconv.ServiceVersionKey.String(os.Getenv("APP_VERSION")),
			attribute.String("environment", os.Getenv("MODE")),
		),
	)
}

// buildSampler reads OTEL_SAMPLE_RATE (float, 0.0–1.0, default 1.0).
// Uses ParentBased so downstream spans follow the sampling decision of
// the upstream caller instead of re-sampling independently.
// Set OTEL_SAMPLE_RATE=1.0 for local/dev, lower (e.g. 0.1) for production.
func buildSampler() sdktrace.Sampler {
	rate, err := sampleRate()
	if err != nil {
		log.Printf("otelutil: warning: %v; using beta.1 default sample rate 1 (100%%)", err)
	}
	return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(rate))
}

// buildExporter returns nil when OTEL_EXPORTER is explicitly empty.
// Invalid configuration is returned to the constructor for a warning + fallback.
func buildExporter(ctx context.Context) (sdktrace.SpanExporter, error) {
	if err := validateExporterConfig(); err != nil {
		return nil, err
	}
	backend := strings.ToLower(os.Getenv("OTEL_EXPORTER"))
	endpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")

	switch backend {
	case "jaeger":
		return buildGRPCExporter(ctx, endpoint, nil)

	case "datadog":
		apiKey := os.Getenv("DD_API_KEY")
		headers := map[string]string{"DD-API-KEY": apiKey}
		protocol := os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
		if protocol == "http/protobuf" {
			return buildHTTPExporter(ctx, endpoint, headers)
		}
		return buildGRPCExporter(ctx, endpoint, headers)

	default:
		// tracing disabled – provider still runs but exports nothing
		return nil, nil
	}
}

// isInsecure returns true when TLS should be disabled.
// Logic: OTEL_EXPORTER_OTLP_INSECURE=true → insecure.
// Default (env unset / false) → TLS enabled (safe for public endpoints).
func isInsecure() bool {
	return strings.ToLower(os.Getenv("OTEL_EXPORTER_OTLP_INSECURE")) == "true"
}

func buildGRPCExporter(ctx context.Context, endpoint string, headers map[string]string) (sdktrace.SpanExporter, error) {
	opts := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpoint(endpoint),
		otlptracegrpc.WithCompressor("gzip"),
	}
	// Private endpoints (plain-text gRPC) need explicit insecure flag.
	// Public endpoints use TLS by default — no WithInsecure().
	if isInsecure() {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}
	if len(headers) > 0 {
		opts = append(opts, otlptracegrpc.WithHeaders(headers))
	}
	return otlptracegrpc.New(ctx, opts...)
}

// buildHTTPExporter handles both http:// and https:// endpoints.
// If the endpoint has no scheme prefix, https is assumed (public-safe default).
func buildHTTPExporter(ctx context.Context, endpoint string, headers map[string]string) (sdktrace.SpanExporter, error) {
	opts := []otlptracehttp.Option{
		otlptracehttp.WithHeaders(headers),
		otlptracehttp.WithCompression(otlptracehttp.GzipCompression),
	}

	authority, scheme, err := parseExporterEndpoint(endpoint, true)
	if err != nil {
		return nil, err
	}
	opts = append(opts, otlptracehttp.WithEndpoint(authority))
	if scheme == "http" {
		opts = append(opts, otlptracehttp.WithInsecure())
	}

	return otlptracehttp.New(ctx, opts...)
}
