package otelutil

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
)

func recording(t *testing.T) (*sdktrace.TracerProvider, *tracetest.SpanRecorder) {
	t.Helper()
	old := otel.GetTracerProvider()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(old); _ = tp.Shutdown(context.Background()) })
	return tp, rec
}

func attributes(s sdktrace.ReadOnlySpan) map[string]interface{} {
	out := map[string]interface{}{}
	for _, a := range s.Attributes() {
		out[string(a.Key)] = a.Value.AsInterface()
	}
	return out
}

func TestCallerNamesAndParent(t *testing.T) {
	tp, rec := recording(t)
	ctx, parent := tp.Tracer("test").Start(context.Background(), "parent")
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/", nil).WithContext(ctx)
	_, a := RecordSpan(c)
	a.End()
	_, b := NewSpan(ctx)
	b.End()
	_, empty := NewSpan(ctx, "")
	empty.End()
	_, named := NewSpan(ctx, "explicit", "ignored")
	named.End()
	parent.End()
	spans := rec.Ended()
	for i := 0; i < 4; i++ {
		if spans[i].Parent().SpanID() != parent.SpanContext().SpanID() {
			t.Fatalf("span %d lost parent", i)
		}
		want := "github.com/erajayatech/go-opentelemetry/v3.TestCallerNamesAndParent"
		if i == 3 {
			want = "explicit"
		}
		if spans[i].Name() != want {
			t.Fatalf("name = %q, want %q", spans[i].Name(), want)
		}
	}
}

func TestHTTPRedisBusinessAndLateAttributes(t *testing.T) {
	tp, rec := recording(t)
	ctx, root := tp.Tracer("test").Start(context.Background(), "root")
	ctx, httpSpan := TraceHTTPRequest(ctx, "shipping", "GET", "https://example.test/path")
	AddBusinessAttribute(httpSpan, "shipping.method", "pickup")
	AddBusinessEvent(httpSpan, "resolved", map[string]interface{}{"s": "value", "i": 1, "i64": int64(2), "f": 1.5, "b": true, "unsupported": []string{"ignored"}})
	// A value resolved after span creation must be set before End.
	httpSpan.SetAttributes(attribute.String("shipping.store", "TEST"))
	RecordHTTPSuccess(httpSpan, 404, 12*time.Millisecond)
	_, redisSpan := TraceRedisOperation(ctx, "GET", "synthetic-key", 1)
	RecordRedisSuccess(redisSpan, 3*time.Millisecond, false)
	redisSpan.End()
	httpSpan.End()
	for _, record := range []func(trace.Span, error){RecordHTTPError, RecordRedisError, func(s trace.Span, err error) { RecordBusinessError(s, "validation", err) }} {
		_, s := NewSpan(ctx, "error")
		record(s, errors.New("synthetic failure"))
		s.End()
	}
	root.End()
	spans := rec.Ended()
	redis := spans[0]
	h := spans[1]
	if redis.Parent().SpanID() != h.SpanContext().SpanID() || h.Parent().SpanID() != root.SpanContext().SpanID() {
		t.Fatal("broken child relationship")
	}
	if h.Name() != "HTTP GET" || h.SpanKind() != trace.SpanKindClient || h.InstrumentationScope().Name != "http-client" {
		t.Fatal("HTTP contract changed")
	}
	ha := attributes(h)
	if ha["http.status_code"] != int64(404) || ha["http.duration_ms"] != int64(12) || ha["shipping.store"] != "TEST" || h.Status().Code != codes.Error {
		t.Fatalf("HTTP attributes/status: %v %v", ha, h.Status())
	}
	if len(h.Events()) != 1 || len(h.Events()[0].Attributes) != 5 {
		t.Fatalf("business event = %v", h.Events())
	}
	ra := attributes(redis)
	if ra["redis.found"] != false || ra["redis.db_index"] != int64(1) || redis.Name() != "Redis GET" {
		t.Fatalf("Redis attributes: %v", ra)
	}
	for _, s := range spans[2:5] {
		if s.Status().Code != codes.Error || len(s.Events()) != 1 {
			t.Fatalf("error not recorded: %v", s)
		}
	}
}

func TestGORMRegistration(t *testing.T) {
	db, err := gorm.Open(nil, &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := SetupGORMTracing(db, "postgresql", "test"); err != nil {
		t.Fatal(err)
	}
	for name, callback := range map[string]func(*gorm.DB){
		"before_query":  db.Callback().Query().Get("otel:before_query"),
		"after_query":   db.Callback().Query().Get("otel:after_query"),
		"before_create": db.Callback().Create().Get("otel:before_create"),
		"after_create":  db.Callback().Create().Get("otel:after_create"),
		"before_update": db.Callback().Update().Get("otel:before_update"),
		"after_update":  db.Callback().Update().Get("otel:after_update"),
		"before_delete": db.Callback().Delete().Get("otel:before_delete"),
		"after_delete":  db.Callback().Delete().Get("otel:after_delete"),
	} {
		if callback == nil {
			t.Fatalf("callback %s not installed", name)
		}
	}
}

func TestGORMCallbacks(t *testing.T) {
	tp, rec := recording(t)
	ctx, parent := tp.Tracer("test").Start(context.Background(), "parent")
	for _, err := range []error{nil, gorm.ErrRecordNotFound, errors.New("synthetic DB failure")} {
		// Exercise the exact callbacks without a DB/network dependency.
		db := &gorm.DB{Config: &gorm.Config{}, Error: err, RowsAffected: 2}
		db.Statement = &gorm.Statement{DB: db, Context: ctx}
		gormBefore("postgresql", "test", "SELECT")(db)
		db.Statement.SQL.WriteString("SELECT * FROM configs WHERE id = $1")
		gormAfter(db)
	}
	parent.End()
	spans := rec.Ended()
	for i, s := range spans[:3] {
		a := attributes(s)
		if s.Name() != "DB SELECT" || s.Parent().SpanID() != parent.SpanContext().SpanID() || !strings.Contains(a["db.statement"].(string), "$1") {
			t.Fatalf("DB span: %v", s)
		}
		want := codes.Ok
		if i == 2 {
			want = codes.Error
		}
		if s.Status().Code != want {
			t.Fatalf("DB status = %v, want %v", s.Status(), want)
		}
	}
}
