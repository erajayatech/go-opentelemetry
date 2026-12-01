// Package otelutil provides OpenTelemetry tracing helpers.
package otelutil

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
)

func TestValidConfigPreflight(t *testing.T) {
	for _, tc := range []struct{ backend, protocol, endpoint string }{
		{"", "", ""}, {"jaeger", "grpc", "[::1]:4317"}, {"jaeger", "", "localhost:4317"},
		{"datadog", "http/protobuf", "https://example.test:443"}, {"datadog", "http/protobuf", "127.0.0.1:4318"},
		{"datadog", "http/protobuf", "http://[::1]:4318"}, {"datadog", "grpc", "localhost:4317"},
	} {
		cleanConfig(t)
		t.Setenv("OTEL_EXPORTER", tc.backend)
		t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", tc.protocol)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", tc.endpoint)
		if err := ValidateConfigFromEnv(); err != nil {
			t.Fatalf("valid configuration rejected: %v", err)
		}
	}
}

func TestFallbackWarningDoesNotExposeValues(t *testing.T) {
	cleanConfig(t)
	t.Setenv("OTEL_EXPORTER", "datadog")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://user:synthetic-password@localhost:4318/?token=synthetic-token")
	t.Setenv("DD_API_KEY", "synthetic-api-key")
	oldTP, oldProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	defer func() { otel.SetTracerProvider(oldTP); otel.SetTextMapPropagator(oldProp) }()
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	tp, err := NewTracerProvider(context.Background())
	if err != nil || tp == nil {
		t.Fatalf("startup = %v", err)
	}
	defer func() {
		if err := tp.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	if !bytes.Contains(output.Bytes(), []byte("OTEL_EXPORTER_OTLP_ENDPOINT")) || !bytes.Contains(output.Bytes(), []byte("export disabled")) {
		t.Fatal("missing actionable fallback warning")
	}
	for _, value := range []string{"synthetic-password", "synthetic-token", "synthetic-api-key", "localhost"} {
		if bytes.Contains(output.Bytes(), []byte(value)) {
			t.Fatal("warning exposed configuration value")
		}
	}
}

func TestHTTPInjectionOverWire(t *testing.T) {
	_, rec := recording(t)
	old := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	defer otel.SetTextMapPropagator(old)
	received := make(chan context.Context, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- otel.GetTextMapPropagator().Extract(context.Background(), propagation.HeaderCarrier(r.Header))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	m, _ := baggage.NewMember("channel", "synthetic")
	bag, _ := baggage.New(m)
	ctx, span := TraceHTTPRequest(baggage.ContextWithBaggage(context.Background(), bag), "downstream", "GET", server.URL)
	defer span.End()
	req, _ := http.NewRequestWithContext(ctx, "GET", server.URL, nil)
	req.Header = nil
	InjectHTTPContext(nil)
	InjectHTTPContext(req)
	client := &http.Client{Timeout: time.Second}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case incoming := <-received:
		if trace.SpanContextFromContext(incoming).SpanID() != span.SpanContext().SpanID() || baggage.FromContext(incoming).Member("channel").Value() != "synthetic" {
			t.Fatal("wire propagation lost context")
		}
	case <-time.After(time.Second):
		t.Fatal("no downstream request")
	}
	if len(rec.Started()) != 1 {
		t.Fatal("extra client span created")
	}
}

func TestGORMNestedAndClonedStatementState(t *testing.T) {
	tp, rec := recording(t)
	ctx, root := tp.Tracer("test").Start(context.Background(), "root")
	db := &gorm.DB{Config: &gorm.Config{}}
	db.Statement = &gorm.Statement{DB: db, Context: ctx}
	gormBefore("postgresql", "test", "INSERT")(db)
	outer := db.Statement.Context
	// GORM clones copy Settings; a clone must not consume the source's active span.
	clone := &gorm.DB{Config: &gorm.Config{}}
	clone.Statement = &gorm.Statement{DB: clone, Context: outer}
	db.Statement.Settings.Range(func(k, v interface{}) bool { clone.Statement.Settings.Store(k, v); return true })
	gormAfter(clone)
	if len(rec.Ended()) != 0 {
		t.Fatal("clone ended source span")
	}
	gormBefore("postgresql", "test", "SELECT")(db)
	gormAfter(db)
	if db.Statement.Context != outer {
		t.Fatal("nested callback did not restore outer")
	}
	gormAfter(db)
	if db.Statement.Context != ctx {
		t.Fatal("outer callback did not restore root")
	}
	root.End()
	spans := rec.Ended()
	if len(spans) != 3 || spans[0].Parent().SpanID() != spans[1].SpanContext().SpanID() || spans[1].Parent().SpanID() != root.SpanContext().SpanID() {
		t.Fatal("nested parenting incorrect")
	}
}
