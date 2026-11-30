package otelutil

import (
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
)

const (
	dbSystemKey    = attribute.Key("db.system")
	dbNameKey      = attribute.Key("db.name")
	dbStatementKey = attribute.Key("db.statement")
	dbOperationKey = attribute.Key("db.operation")
	dbDurationKey  = attribute.Key("db.duration_ms")
	dbSuccessKey   = attribute.Key("db.success")
	dbErrorKey     = attribute.Key("db.error")
	dbRowCountKey  = attribute.Key("db.rows_affected")
)

// SetupGORMTracing registers OTEL callbacks on the provided GORM DB.
// dbSystem follows OpenTelemetry semconv: "postgresql", "mysql", etc.
func SetupGORMTracing(db *gorm.DB, dbSystem, dbName string) {
	cb := db.Callback()

	cb.Query().Before("gorm:query").Register("otel:before_query", gormBefore(dbSystem, dbName, "SELECT"))
	cb.Query().After("gorm:query").Register("otel:after_query", gormAfter)

	cb.Create().Before("gorm:create").Register("otel:before_create", gormBefore(dbSystem, dbName, "INSERT"))
	cb.Create().After("gorm:create").Register("otel:after_create", gormAfter)

	cb.Update().Before("gorm:update").Register("otel:before_update", gormBefore(dbSystem, dbName, "UPDATE"))
	cb.Update().After("gorm:update").Register("otel:after_update", gormAfter)

	cb.Delete().Before("gorm:delete").Register("otel:before_delete", gormBefore(dbSystem, dbName, "DELETE"))
	cb.Delete().After("gorm:delete").Register("otel:after_delete", gormAfter)
}

func gormBefore(dbSystem, dbName, op string) func(*gorm.DB) {
	return func(db *gorm.DB) {
		if db.Statement == nil || db.Statement.Context == nil {
			return
		}
		ctx, span := otel.Tracer("database").Start(
			db.Statement.Context,
			"DB "+op,
			trace.WithSpanKind(trace.SpanKindClient),
			trace.WithAttributes(
				dbSystemKey.String(dbSystem),
				dbNameKey.String(dbName),
				dbOperationKey.String(op),
			),
		)
		db.InstanceSet("otel:span", span)
		db.InstanceSet("otel:start", time.Now())
		db.Statement.Context = ctx
	}
}

func gormAfter(db *gorm.DB) {
	raw, ok := db.InstanceGet("otel:span")
	if !ok {
		return
	}
	span, ok := raw.(trace.Span)
	if !ok {
		return
	}
	defer span.End()

	if db.Statement != nil && db.Statement.SQL.String() != "" {
		span.SetAttributes(dbStatementKey.String(db.Statement.SQL.String()))
	}

	var duration time.Duration
	if startRaw, ok := db.InstanceGet("otel:start"); ok {
		if st, ok := startRaw.(time.Time); ok {
			duration = time.Since(st)
		}
	}

	if db.Error != nil && db.Error != gorm.ErrRecordNotFound {
		span.SetAttributes(dbSuccessKey.Bool(false), dbErrorKey.String(db.Error.Error()))
		span.RecordError(db.Error)
		span.SetStatus(codes.Error, db.Error.Error())
		return
	}

	rows := int64(0)
	if db.Statement != nil {
		rows = db.Statement.RowsAffected
	}
	span.SetAttributes(
		dbSuccessKey.Bool(true),
		dbDurationKey.Int64(duration.Milliseconds()),
		dbRowCountKey.Int64(rows),
	)
	span.SetStatus(codes.Ok, "")
}
