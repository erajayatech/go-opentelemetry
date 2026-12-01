package otelutil

import (
	"bytes"
	"context"
	"encoding/pem"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type recoveryRow struct {
	ID    uint
	Value string
}

// Exercise every installation boundary against a real driver, not helper calls.
func TestGORMRegistrationRecoverySQLite(t *testing.T) {
	operations := []struct {
		name    string
		install func(*gorm.DB, string, string, string, func(*gorm.DB)) error
	}{
		{"query", func(db *gorm.DB, before, after, name string, fn func(*gorm.DB)) error {
			return db.Callback().Query().Before(before).After(after).Register(name, fn)
		}},
		{"create", func(db *gorm.DB, before, after, name string, fn func(*gorm.DB)) error {
			return db.Callback().Create().Before(before).After(after).Register(name, fn)
		}},
		{"update", func(db *gorm.DB, before, after, name string, fn func(*gorm.DB)) error {
			return db.Callback().Update().Before(before).After(after).Register(name, fn)
		}},
		{"delete", func(db *gorm.DB, before, after, name string, fn func(*gorm.DB)) error {
			return db.Callback().Delete().Before(before).After(after).Register(name, fn)
		}},
	}
	for _, op := range operations {
		for _, position := range []string{"before", "after"} {
			t.Run(op.name+"/"+position, func(t *testing.T) {
				_, rec := recording(t)
				db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "recovery.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
				if err != nil {
					t.Fatal(err)
				}
				sqlDB, err := db.DB()
				if err != nil {
					t.Fatal(err)
				}
				sqlDB.SetMaxOpenConns(1)
				t.Cleanup(func() {
					if err := sqlDB.Close(); err != nil {
						t.Error(err)
					}
				})
				if err := db.AutoMigrate(&recoveryRow{}); err != nil {
					t.Fatal(err)
				}
				var calls atomic.Int64
				target := "otel:" + position + "_" + op.name
				before, after := target, "gorm:"+op.name
				if position == "after" {
					before, after = after, before
				}
				if err := op.install(db, before, after, "app:business", func(*gorm.DB) { calls.Add(1) }); err != nil {
					t.Fatal(err)
				}
				for attempt := 0; attempt < 2; attempt++ {
					err := SetupGORMTracing(db, "sqlite", "synthetic")
					if err == nil || !strings.Contains(err.Error(), "conflicting callback") || strings.Contains(err.Error(), "rollback callback") {
						t.Fatalf("expected recovered ordering conflict, got %v", err)
					}
					for _, name := range []string{"otel:before_query", "otel:after_query", "otel:before_create", "otel:after_create", "otel:before_update", "otel:after_update", "otel:before_delete", "otel:after_delete"} {
						if db.Callback().Query().Get(name) != nil || db.Callback().Create().Get(name) != nil || db.Callback().Update().Get(name) != nil || db.Callback().Delete().Get(name) != nil {
							t.Fatalf("partial registration remains: %s", name)
						}
					}
					if db.Error != nil {
						t.Fatalf("setup polluted DB error: %v", db.Error)
					}
					// Startup continues; each transaction must persist and subsequently remove data.
					exerciseRecoveryCRUD(t, db)
				}
				var wg sync.WaitGroup
				for i := 0; i < 4; i++ {
					wg.Add(1)
					go func() { defer wg.Done(); exerciseRecoveryCRUD(t, db) }()
				}
				wg.Wait()
				if calls.Load() < 6 {
					t.Fatalf("business callback lost: calls=%d", calls.Load())
				}
				if len(rec.Started()) != 0 {
					t.Fatal("partial telemetry still active after rollback")
				}
				// Remove the application's conflicting constraint, then a clean retry works.
				switch op.name {
				case "query":
					err = db.Callback().Query().Remove("app:business")
				case "create":
					err = db.Callback().Create().Remove("app:business")
				case "update":
					err = db.Callback().Update().Remove("app:business")
				case "delete":
					err = db.Callback().Delete().Remove("app:business")
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := SetupGORMTracing(db, "sqlite", "synthetic"); err != nil {
					t.Fatal(err)
				}
				exerciseRecoveryCRUD(t, db)
				if len(rec.Ended()) == 0 {
					t.Fatal("successful retry did not trace DB operations")
				}
			})
		}
	}
}

func exerciseRecoveryCRUD(t *testing.T, db *gorm.DB) {
	t.Helper()
	row := recoveryRow{Value: "original"}
	err := db.Transaction(func(tx *gorm.DB) error {
		if result := tx.Create(&row); result.Error != nil {
			return result.Error
		} else if result.RowsAffected != 1 || row.ID == 0 {
			return fmt.Errorf("create did not execute")
		}
		if result := tx.Model(&row).Update("value", "updated"); result.Error != nil {
			return result.Error
		} else if result.RowsAffected != 1 {
			return fmt.Errorf("update did not execute")
		}
		return nil
	})
	if err != nil {
		t.Error(err)
		return
	}
	// An independent query proves COMMIT reached the database.
	var persisted recoveryRow
	if err := db.First(&persisted, row.ID).Error; err != nil {
		t.Error(err)
		return
	}
	if persisted.ID != row.ID || persisted.Value != "updated" {
		t.Error("committed update missing")
		return
	}
	// Concurrent workers own different inserts; deletion is tested separately below.
	row = recoveryRow{Value: "delete"}
	if err := db.Create(&row).Error; err != nil {
		t.Error(err)
		return
	}
	if result := db.Delete(&row); result.Error != nil || result.RowsAffected != 1 {
		t.Errorf("delete failed: %v rows=%d", result.Error, result.RowsAffected)
		return
	}
	var count int64
	if err := db.Model(&recoveryRow{}).Where("id = ?", row.ID).Count(&count).Error; err != nil || count != 0 {
		t.Errorf("delete not persisted: %v count=%d", err, count)
	}
	rollback := fmt.Errorf("synthetic business rollback")
	rolledBack := recoveryRow{Value: "rollback"}
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&rolledBack).Error; err != nil {
			return err
		}
		return rollback
	}); err != rollback {
		t.Errorf("business error changed: %v", err)
	}
	// SQLite may reuse a rolled-back ID in another worker; check the value too.
	if err := db.Model(&recoveryRow{}).Where("id = ? AND value = ?", rolledBack.ID, "rollback").Count(&count).Error; err != nil || count != 0 {
		t.Errorf("transaction rollback not preserved: %v count=%d", err, count)
	}
}

func TestEndpointCanonicalAndInvalidFallback(t *testing.T) {
	for _, prefix := range []string{"http://", "HTTP://", "HtTp://", "https://", "HTTPS://", ""} {
		t.Run(prefix, func(t *testing.T) {
			cleanEndpointConfig(t)
			var received atomic.Int64
			tls := prefix == "" || strings.EqualFold(prefix, "https://")
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if (r.TLS != nil) != tls {
					t.Error("transport differs from validated scheme")
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/traces" || r.Header.Get("DD-API-KEY") != "synthetic" {
					t.Error("unexpected OTLP request")
				}
				received.Add(1)
				w.Header().Set("Content-Type", "application/x-protobuf")
			}))
			if tls {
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
			t.Setenv("OTEL_EXPORTER", "datadog")
			t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", prefix+strings.TrimPrefix(strings.TrimPrefix(server.URL, "http://"), "https://"))
			t.Setenv("DD_API_KEY", "synthetic")
			if err := ValidateConfigFromEnv(); err != nil {
				t.Fatal(err)
			}
			withEndpointProvider(t, func(ctx context.Context) { _, span := otel.Tracer("test").Start(ctx, "canonical"); span.End() })
			if received.Load() != 1 {
				t.Fatalf("wire requests=%d", received.Load())
			}
		})
	}
	for _, suffix := range []string{"#", "#fragment", "?", "?token=synthetic", "/path", "/", ":invalid"} {
		t.Run("invalid"+suffix, func(t *testing.T) {
			cleanEndpointConfig(t)
			var received atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { received.Add(1) }))
			defer server.Close()
			t.Setenv("OTEL_EXPORTER", "datadog")
			t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL+suffix)
			if err := ValidateConfigFromEnv(); err == nil {
				t.Fatal("invalid endpoint accepted")
			}
			var output bytes.Buffer
			old := log.Writer()
			log.SetOutput(&output)
			defer log.SetOutput(old)
			withEndpointProvider(t, func(ctx context.Context) { _, span := otel.Tracer("test").Start(ctx, "business-continues"); span.End() })
			warning := output.String()
			if !strings.Contains(warning, "OTEL_EXPORTER_OTLP_ENDPOINT") || !strings.Contains(warning, "export disabled; application continues") {
				t.Fatal("missing fallback warning")
			}
			if strings.Contains(warning, server.URL) || strings.Contains(warning, "synthetic") {
				t.Fatal("warning exposed configuration")
			}
			if received.Load() != 0 {
				t.Fatal("invalid config exported")
			}
		})
	}
	for _, endpoint := range []string{"HTTPS://example.test:443", "https://example.test:443", "example.test:443", "HTTP://[::1]:4318"} {
		authority, scheme, err := parseExporterEndpoint(endpoint, true)
		if err != nil || strings.Contains(authority, "://") || (scheme != "http" && scheme != "https") {
			t.Fatalf("canonical parsing failed: %v", err)
		}
	}
}

func cleanEndpointConfig(t *testing.T) {
	t.Helper()
	cleanConfig(t)
	for _, key := range []string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_INSECURE", "OTEL_EXPORTER_OTLP_TRACES_HEADERS", "OTEL_EXPORTER_OTLP_HEADERS", "OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", "OTEL_EXPORTER_OTLP_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CLIENT_KEY", "OTEL_EXPORTER_OTLP_CLIENT_KEY"} {
		t.Setenv(key, "")
	}
}

func withEndpointProvider(t *testing.T, business func(context.Context)) {
	t.Helper()
	oldTP, oldProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	defer func() { otel.SetTracerProvider(oldTP); otel.SetTextMapPropagator(oldProp) }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tp, err := NewTracerProvider(ctx)
	if err != nil || tp == nil {
		t.Fatalf("startup failed: %v", err)
	}
	defer func() {
		if err := tp.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	}()
	business(ctx)
	if err := tp.ForceFlush(ctx); err != nil {
		t.Fatal(err)
	}
}
