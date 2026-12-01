package otelutil

import (
	"bytes"
	"context"
	"encoding/pem"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// The SDK constructs its request lazily: New succeeds but ExportSpans fails.
func TestAuthoritySDKRuntimeReproduction(t *testing.T) {
	for _, endpoint := range []string{"localhost:+4318", "bad|host:4318"} {
		t.Run(endpoint, func(t *testing.T) {
			cleanEndpointConfig(t)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpoint(endpoint), otlptracehttp.WithInsecure())
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := exporter.Shutdown(ctx); err != nil {
					t.Error(err)
				}
			}()
			rec := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
			_, span := tp.Tracer("repro").Start(ctx, "synthetic")
			span.End()
			if err := exporter.ExportSpans(ctx, rec.Ended()); err == nil {
				t.Fatal("SDK unexpectedly accepted malformed authority")
			} else {
				t.Logf("SDK export rejected authority: %v", err)
			}
			if err := tp.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestInvalidAuthorityFallback(t *testing.T) {
	for _, endpoint := range []string{"localhost:+4318", "bad|host:4318", "http://localhost:+4318", "http://bad|host:4318"} {
		for _, protocol := range []string{"http/protobuf", "grpc"} {
			t.Run(protocol+"/"+endpoint, func(t *testing.T) {
				cleanEndpointConfig(t)
				t.Setenv("OTEL_EXPORTER", "datadog")
				t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", protocol)
				t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", endpoint)
				t.Setenv("DD_API_KEY", "synthetic-secret-key")
				if err := ValidateConfigFromEnv(); err == nil {
					t.Fatal("preflight accepted malformed authority")
				}
				exporter, err := buildExporter(context.Background())
				if err == nil || exporter != nil {
					t.Fatal("builder disagrees with preflight")
				}
				// The HTTP builder must also reject direct calls before SDK initialization.
				if exporter, err := buildHTTPExporter(context.Background(), endpoint, nil); err == nil || exporter != nil {
					t.Fatal("HTTP builder accepted malformed authority")
				}
				var output bytes.Buffer
				old := log.Writer()
				log.SetOutput(&output)
				defer log.SetOutput(old)
				withEndpointProvider(t, func(ctx context.Context) { _, span := otel.Tracer("test").Start(ctx, "business-continues"); span.End() })
				warning := output.String()
				if !strings.Contains(warning, "OTEL_EXPORTER_OTLP_ENDPOINT") || !strings.Contains(warning, "export disabled; application continues") {
					t.Fatal("missing field-specific fallback warning")
				}
				for _, value := range []string{endpoint, "localhost", "bad|host", "synthetic-secret-key"} {
					if strings.Contains(warning, value) {
						t.Fatal("warning exposed configuration")
					}
				}
			})
		}
	}
}

func TestValidAuthorityOverWire(t *testing.T) {
	for _, tc := range []struct {
		name, network, address, host, prefix string
		tls                                  bool
	}{
		{"dns", "tcp4", "127.0.0.1:0", "localhost", "http://", false},
		{"uppercase-dns-scheme", "tcp4", "127.0.0.1:0", "LOCALHOST", "HTTP://", false},
		{"ipv6", "tcp6", "[::1]:0", "::1", "http://", false},
		{"ipv6-tls", "tcp6", "[::1]:0", "::1", "HTTPS://", true},
		{"ipv6-bare-tls", "tcp6", "[::1]:0", "::1", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cleanEndpointConfig(t)
			listener, err := net.Listen(tc.network, tc.address)
			if err != nil {
				t.Fatal(err)
			}
			var received atomic.Int64
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if (r.TLS != nil) != tc.tls || r.Method != http.MethodPost || r.URL.Path != "/v1/traces" || r.Header.Get("DD-API-KEY") != "synthetic" {
					t.Error("unexpected OTLP request or transport")
				}
				received.Add(1)
				w.Header().Set("Content-Type", "application/x-protobuf")
			}))
			if err := server.Listener.Close(); err != nil {
				t.Fatal(err)
			}
			server.Listener = listener
			if tc.tls {
				server.StartTLS()
				certFile := filepath.Join(t.TempDir(), "collector.pem")
				if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", certFile)
			} else {
				server.Start()
			}
			defer server.Close()
			_, port, err := net.SplitHostPort(listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("OTEL_EXPORTER", "datadog")
			t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", tc.prefix+net.JoinHostPort(tc.host, port))
			t.Setenv("DD_API_KEY", "synthetic")
			if err := ValidateConfigFromEnv(); err != nil {
				t.Fatal(err)
			}
			withEndpointProvider(t, func(ctx context.Context) { _, span := otel.Tracer("test").Start(ctx, "wire"); span.End() })
			if received.Load() != 1 {
				t.Fatalf("wire requests=%d", received.Load())
			}
		})
	}
}
