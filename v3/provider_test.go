package otelutil

import (
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

func TestProviderResourceSamplingAndPropagation(t *testing.T) {
	oldTP, oldProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() { otel.SetTracerProvider(oldTP); otel.SetTextMapPropagator(oldProp) })
	t.Setenv("OTEL_EXPORTER", "")
	t.Setenv("APP_NAME", "shipping-test")
	t.Setenv("APP_VERSION", "local")
	t.Setenv("MODE", "test")
	tp, err := NewTracerProvider(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tp.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	if otel.GetTracerProvider() != tp {
		t.Fatal("global provider not set")
	}
	res, err := buildResource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	vals := map[string]string{}
	for _, a := range res.Attributes() {
		vals[string(a.Key)] = a.Value.AsString()
	}
	if vals["service.name"] != "shipping-test" || vals["service.version"] != "local" || vals["environment"] != "test" {
		t.Fatalf("resource = %v", vals)
	}
	member, err := baggage.NewMember("shipping.channel", "test")
	if err != nil {
		t.Fatal(err)
	}
	bag, err := baggage.New(member)
	if err != nil {
		t.Fatal(err)
	}
	ctx := baggage.ContextWithBaggage(context.Background(), bag)
	ctx, span := RecordSpan(ctx)
	defer span.End()
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	extracted := otel.GetTextMapPropagator().Extract(context.Background(), carrier)
	if trace.SpanContextFromContext(extracted).TraceID() != span.SpanContext().TraceID() || baggage.FromContext(extracted).Member("shipping.channel").Value() != "test" {
		t.Fatalf("propagation = %v", carrier)
	}
	for _, v := range []string{"", "invalid", "-1", "2", "NaN", "0", "1", "0.25"} {
		t.Run("rate="+v, func(t *testing.T) {
			t.Setenv("OTEL_SAMPLE_RATE", v)
			s := buildSampler()
			decision := s.ShouldSample(sdktrace.SamplingParameters{ParentContext: context.Background(), TraceID: span.SpanContext().TraceID()}).Decision
			if v == "0" && decision != sdktrace.Drop {
				t.Fatal("zero rate must drop roots")
			}
			if v != "0" && v != "0.25" && decision != sdktrace.RecordAndSample {
				t.Fatal("default/invalid rate must sample roots")
			}
			for _, sampled := range []bool{false, true} {
				flags := trace.TraceFlags(0)
				if sampled {
					flags = trace.FlagsSampled
				}
				remote := trace.NewSpanContext(trace.SpanContextConfig{TraceID: span.SpanContext().TraceID(), SpanID: span.SpanContext().SpanID(), TraceFlags: flags, Remote: true})
				result := s.ShouldSample(sdktrace.SamplingParameters{ParentContext: trace.ContextWithRemoteSpanContext(context.Background(), remote), TraceID: remote.TraceID()})
				if (result.Decision == sdktrace.RecordAndSample) != sampled {
					t.Fatal("upstream sampling ignored")
				}
			}
		})
	}
	for _, name := range []string{""} {
		t.Setenv("OTEL_EXPORTER", name)
		e, err := buildExporter(context.Background())
		if e != nil || err != nil {
			t.Fatal("disabled exporter contract changed")
		}
	}
}

func exportTestSpan(t *testing.T, e sdktrace.SpanExporter) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	defer func() {
		if err := e.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	}()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	defer func() {
		if err := tp.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	}()
	_, s := tp.Tracer("test").Start(ctx, "export-test")
	s.End()
	if err := e.ExportSpans(ctx, rec.Ended()); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPExporterWire(t *testing.T) {
	received := make(chan *collector.ExportTraceServiceRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/traces" || r.Header.Get("DD-API-KEY") != "synthetic-test" {
			t.Errorf("unexpected request path/header")
		}
		var reader io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			defer func() {
				if err := gz.Close(); err != nil {
					t.Error(err)
				}
			}()
			reader = gz
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			t.Error(err)
			return
		}
		msg := &collector.ExportTraceServiceRequest{}
		if err := proto.Unmarshal(data, msg); err != nil {
			t.Error(err)
		}
		received <- msg
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(200)
	}))
	defer server.Close()
	t.Setenv("OTEL_EXPORTER", "datadog")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("DD_API_KEY", "synthetic-test")
	e, err := buildExporter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	exportTestSpan(t, e)
	select {
	case msg := <-received:
		if len(msg.ResourceSpans) != 1 {
			t.Fatalf("exported payload = %v", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("no OTLP HTTP request")
	}
}

type testCollector struct {
	collector.UnimplementedTraceServiceServer
	received chan *collector.ExportTraceServiceRequest
}

func (s *testCollector) Export(_ context.Context, r *collector.ExportTraceServiceRequest) (*collector.ExportTraceServiceResponse, error) {
	s.received <- r
	return &collector.ExportTraceServiceResponse{}, nil
}

func TestGRPCExporterWire(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan *collector.ExportTraceServiceRequest, 2)
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req interface{}, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		if len(md.Get("dd-api-key")) != 1 || md.Get("dd-api-key")[0] != "synthetic-test" {
			t.Error("missing synthetic datadog header")
		}
		return handler(ctx, req)
	}))
	collector.RegisterTraceServiceServer(server, &testCollector{received: received})
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	defer func() { server.Stop(); <-done }()
	t.Setenv("OTEL_EXPORTER", "datadog")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", listener.Addr().String())
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")
	t.Setenv("DD_API_KEY", "synthetic-test")
	e, err := buildExporter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	exportTestSpan(t, e)
	select {
	case msg := <-received:
		if len(msg.ResourceSpans) != 1 {
			t.Fatal("empty gRPC payload")
		}
	case <-time.After(time.Second):
		t.Fatal("no OTLP gRPC request")
	}
	for _, v := range []string{"", "false", "TRUE", "true"} {
		t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", v)
		if isInsecure() != (v == "true" || v == "TRUE") {
			t.Fatal("TLS flag changed")
		}
	}
}
