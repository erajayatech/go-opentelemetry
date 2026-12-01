// Public-API regression assertions adapted from the CTO's reproducer.
package otelutil_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	otelutil "github.com/erajayatech/go-opentelemetry/v3"
	"go.opentelemetry.io/otel"
	"gorm.io/gorm"
)

func TestRegistrationErrorPreservesBusinessCallbacks(t *testing.T) {
	db, err := gorm.Open(nil, &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	if err := db.Callback().Create().Register("gorm:create", func(*gorm.DB) { calls++ }); err != nil {
		t.Fatal(err)
	}
	// This ordering is valid while the optional telemetry callback is absent.
	if err := db.Callback().Create().After("gorm:create").Before("otel:before_create").Register("app:after", func(*gorm.DB) {}); err != nil {
		t.Fatal(err)
	}
	db.Callback().Create().Execute(db)
	if calls != 1 {
		t.Fatalf("bad fixture: calls=%d", calls)
	}
	err = otelutil.SetupGORMTracing(db, "postgresql", "synthetic")
	if err == nil {
		t.Fatal("fixture did not trigger registration conflict")
	}
	db.Callback().Create().Execute(db)
	if calls != 2 {
		t.Fatalf("telemetry setup failure disabled business callback: calls=%d, setup error=%v", calls, err)
	}
}

func config(t *testing.T, endpoint string) {
	t.Helper()
	for _, k := range []string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_INSECURE", "OTEL_EXPORTER_OTLP_TRACES_HEADERS", "OTEL_EXPORTER_OTLP_HEADERS", "OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", "OTEL_EXPORTER_OTLP_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CLIENT_KEY", "OTEL_EXPORTER_OTLP_CLIENT_KEY"} {
		t.Setenv(k, "")
	}
	t.Setenv("OTEL_EXPORTER", "datadog")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", endpoint)
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "false")
	t.Setenv("OTEL_SAMPLE_RATE", "1")
	t.Setenv("DD_API_KEY", "synthetic-test")
}

func TestRejectEmptyFragment(t *testing.T) {
	config(t, "http://127.0.0.1:4318#")
	if err := otelutil.ValidateConfigFromEnv(); err == nil {
		t.Fatal("fragment delimiter accepted although builder retains it in SDK host")
	}
}

func TestAcceptedUppercaseSchemeCanExport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	config(t, strings.Replace(server.URL, "http://", "HTTP://", 1))
	if err := otelutil.ValidateConfigFromEnv(); err != nil {
		t.Fatal(err)
	}
	oldTP, oldProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	defer func() { otel.SetTracerProvider(oldTP); otel.SetTextMapPropagator(oldProp) }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tp, err := otelutil.NewTracerProvider(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tp.Shutdown(ctx) }()
	_, span := otelutil.NewSpan(ctx, "synthetic")
	span.End()
	if err := tp.ForceFlush(ctx); err != nil {
		t.Fatalf("preflight accepted unusable endpoint: %v", err)
	}
}
