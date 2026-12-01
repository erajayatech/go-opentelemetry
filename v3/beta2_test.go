package otelutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
)

func cleanConfig(t *testing.T) {
	t.Helper()
	for _, k := range []string{"OTEL_EXPORTER", "OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_INSECURE", "OTEL_SAMPLE_RATE"} {
		t.Setenv(k, "")
	}
}

func TestInvalidConfigWarnsAndStarts(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"OTEL_EXPORTER", "typo"}, {"OTEL_SAMPLE_RATE", "NaN"}, {"OTEL_SAMPLE_RATE", "+Inf"}, {"OTEL_SAMPLE_RATE", "-0.1"}, {"OTEL_SAMPLE_RATE", "1.1"}, {"OTEL_SAMPLE_RATE", "bad"},
		{"OTEL_EXPORTER_OTLP_PROTOCOL", "http/json"}, {"OTEL_EXPORTER_OTLP_INSECURE", "truthy"},
	} {
		t.Run(tc.key+tc.value, func(t *testing.T) {
			cleanConfig(t)
			t.Setenv(tc.key, tc.value)
			oldTP, oldProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
			defer func() { otel.SetTracerProvider(oldTP); otel.SetTextMapPropagator(oldProp) }()
			var warnings bytes.Buffer
			oldOutput := log.Writer()
			log.SetOutput(&warnings)
			defer log.SetOutput(oldOutput)
			tp, err := NewTracerProvider(context.Background())
			if err != nil || tp == nil {
				t.Fatalf("invalid config blocked startup: %v", err)
			}
			defer func() {
				if err := tp.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			if !strings.Contains(warnings.String(), tc.key) {
				t.Fatalf("missing field-specific warning: %s", warnings.String())
			}
		})
	}
}

func TestEndpointValidation(t *testing.T) {
	for _, tc := range []struct{ backend, protocol, endpoint string }{
		{"jaeger", "", ""}, {"jaeger", "http/protobuf", "localhost:4317"},
		{"jaeger", "grpc", "https://localhost:4317"}, {"datadog", "http/protobuf", "http://user:password@localhost:4318"},
		{"datadog", "http/protobuf", "http://localhost:4318/v1/traces"}, {"datadog", "grpc", "localhost:99999"},
		{"datadog", "http/protobuf", "localhost:4318?token=secret"},
	} {
		t.Run(tc.backend+tc.endpoint, func(t *testing.T) {
			cleanConfig(t)
			t.Setenv("OTEL_EXPORTER", tc.backend)
			t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", tc.protocol)
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", tc.endpoint)
			e, err := buildExporter(context.Background())
			if e != nil {
				_ = e.Shutdown(context.Background())
			}
			if err == nil {
				t.Fatal("invalid endpoint/protocol accepted")
			}
			if strings.Contains(err.Error(), "password") || strings.Contains(err.Error(), "secret") {
				t.Fatal("error leaked endpoint credentials")
			}
		})
	}
}

func TestHTTPStatusSemantics(t *testing.T) {
	_, rec := recording(t)
	for _, code := range []int{200, 302, 404, 500} {
		_, s := TraceHTTPRequest(context.Background(), "test", "GET", "https://example.test")
		RecordHTTPSuccess(s, code, time.Millisecond)
		s.End()
		got := rec.Ended()[len(rec.Ended())-1]
		want := codes.Unset
		if code >= 400 {
			want = codes.Error
		}
		if got.Status().Code != want || attributes(got)["http.status_code"] != int64(code) {
			t.Fatalf("HTTP %d = %v", code, got.Status())
		}
	}
	_, s := NewSpan(context.Background(), "failure")
	RecordHTTPError(s, errors.New("transport"))
	RecordHTTPSuccess(s, 200, time.Millisecond)
	s.End()
	if rec.Ended()[4].Status().Code != codes.Error {
		t.Fatal("response overwrote transport failure")
	}
}

func TestInjectHTTPContextNoExtraSpan(t *testing.T) {
	tp, rec := recording(t)
	old := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	t.Cleanup(func() { otel.SetTextMapPropagator(old) })
	m, _ := baggage.NewMember("channel", "test")
	bag, _ := baggage.New(m)
	ctx, parent := tp.Tracer("test").Start(baggage.ContextWithBaggage(context.Background(), bag), "parent")
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://example.test", nil)
	InjectHTTPContext(req)
	extracted := otel.GetTextMapPropagator().Extract(context.Background(), propagation.HeaderCarrier(req.Header))
	if !trace.SpanContextFromContext(extracted).Equal(parent.SpanContext().WithRemote(true)) || baggage.FromContext(extracted).Member("channel").Value() != "test" {
		t.Fatal("context not injected")
	}
	if len(rec.Started()) != 1 {
		t.Fatal("injection created extra span")
	}
	parent.End()
}

func TestGORMRegistrationFailureAndReuse(t *testing.T) {
	if err := SetupGORMTracing(nil, "postgresql", "test"); err == nil {
		t.Fatal("nil DB accepted")
	}
	db, err := gorm.Open(nil, &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := SetupGORMTracing(db, "postgresql", "test"); err != nil {
		t.Fatal(err)
	}
	if err := SetupGORMTracing(db, "postgresql", "test"); err == nil {
		t.Fatal("duplicate registration accepted")
	}
	tp, rec := recording(t)
	ctx, parent := tp.Tracer("test").Start(context.Background(), "parent")
	owned := &gorm.DB{Config: &gorm.Config{}}
	owned.Statement = &gorm.Statement{DB: owned, Context: ctx}
	for _, dbErr := range []error{nil, fmt.Errorf("wrapped: %w", gorm.ErrRecordNotFound), errors.New("db failure")} {
		owned.Error = dbErr
		gormBefore("postgresql", "test", "SELECT")(owned)
		gormAfter(owned)
		if owned.Error != dbErr {
			t.Fatal("tracing changed business DB error")
		}
		if owned.Statement.Context != ctx {
			t.Fatal("statement context not restored")
		}
		if _, ok := owned.Statement.Settings.Load(gormStateKey(owned.Statement)); ok {
			t.Fatal("ended span retained")
		}
		gormAfter(owned) // safe if cleanup is called twice
	}
	parent.End()
	if len(rec.Ended()) != 4 {
		t.Fatalf("spans = %d", len(rec.Ended()))
	}
	for i, s := range rec.Ended()[:3] {
		if s.Parent().SpanID() != parent.SpanContext().SpanID() {
			t.Fatal("reused statement inherited ended span")
		}
		want := codes.Ok
		if i == 2 {
			want = codes.Error
		}
		if s.Status().Code != want {
			t.Fatalf("status = %v", s.Status())
		}
	}
}
