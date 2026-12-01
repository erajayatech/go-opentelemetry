package otelutil

import (
	"context"
	"errors"
	"fmt"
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

// SetupGORMTracing registers callbacks once, before concurrent DB use.
// It returns registration errors without modifying the application's DB error.
// Duplicate names are rejected before any changes. On registration failure it
// removes all callbacks installed by this call, including the failed one, to
// recompile business processors. Any rollback errors are joined to the error;
// callers must not assume recovery succeeded in that exceptional case.
func SetupGORMTracing(db *gorm.DB, dbSystem, dbName string) error {
	if db == nil || db.Config == nil {
		return fmt.Errorf("nil GORM DB/config")
	}
	cb := db.Callback()
	if cb == nil {
		return fmt.Errorf("uninitialized GORM callbacks")
	}
	registrations := []struct {
		name     string
		existing func() func(*gorm.DB)
		register func() error
		remove   func(string) error
	}{
		{name: "otel:before_query",
			remove:   cb.Query().Remove,
			existing: func() func(*gorm.DB) { return cb.Query().Get("otel:before_query") },
			register: func() error {
				return cb.Query().Before("gorm:query").Register("otel:before_query", gormBefore(dbSystem, dbName, "SELECT"))
			},
		},
		{name: "otel:after_query",
			remove:   cb.Query().Remove,
			existing: func() func(*gorm.DB) { return cb.Query().Get("otel:after_query") },
			register: func() error { return cb.Query().After("gorm:query").Register("otel:after_query", gormAfter) },
		},
		{name: "otel:before_create",
			remove:   cb.Create().Remove,
			existing: func() func(*gorm.DB) { return cb.Create().Get("otel:before_create") },
			register: func() error {
				return cb.Create().Before("gorm:create").Register("otel:before_create", gormBefore(dbSystem, dbName, "INSERT"))
			},
		},
		{name: "otel:after_create",
			remove:   cb.Create().Remove,
			existing: func() func(*gorm.DB) { return cb.Create().Get("otel:after_create") },
			register: func() error { return cb.Create().After("gorm:create").Register("otel:after_create", gormAfter) },
		},
		{name: "otel:before_update",
			remove:   cb.Update().Remove,
			existing: func() func(*gorm.DB) { return cb.Update().Get("otel:before_update") },
			register: func() error {
				return cb.Update().Before("gorm:update").Register("otel:before_update", gormBefore(dbSystem, dbName, "UPDATE"))
			},
		},
		{name: "otel:after_update",
			remove:   cb.Update().Remove,
			existing: func() func(*gorm.DB) { return cb.Update().Get("otel:after_update") },
			register: func() error { return cb.Update().After("gorm:update").Register("otel:after_update", gormAfter) },
		},
		{name: "otel:before_delete",
			remove:   cb.Delete().Remove,
			existing: func() func(*gorm.DB) { return cb.Delete().Get("otel:before_delete") },
			register: func() error {
				return cb.Delete().Before("gorm:delete").Register("otel:before_delete", gormBefore(dbSystem, dbName, "DELETE"))
			},
		},
		{name: "otel:after_delete",
			remove:   cb.Delete().Remove,
			existing: func() func(*gorm.DB) { return cb.Delete().Get("otel:after_delete") },
			register: func() error { return cb.Delete().After("gorm:delete").Register("otel:after_delete", gormAfter) },
		},
	}
	for _, r := range registrations {
		if r.existing() != nil {
			return fmt.Errorf("callback %s already registered", r.name)
		}
	}
	for i, r := range registrations {
		if err := r.register(); err != nil {
			registrationErr := fmt.Errorf("register callback %s: %w", r.name, err)
			// Register appends before compiling, including on failure. Remove
			// the failed callback first to recompile the affected processor,
			// then undo all earlier telemetry registrations. Never remove a
			// pre-existing callback (the duplicate preflight above owns none).
			for j := i; j >= 0; j-- {
				if rollbackErr := registrations[j].remove(registrations[j].name); rollbackErr != nil {
					registrationErr = errors.Join(registrationErr, fmt.Errorf("rollback callback %s: %w", registrations[j].name, rollbackErr))
				}
			}
			return registrationErr
		}
	}
	return nil
}

// Statement identity keeps Settings copied by GORM clones from consuming another
// operation's state. The stack handles nested callbacks on the same statement.
func gormStateKey(statement *gorm.Statement) string {
	return fmt.Sprintf("%p:otelutil:v3:state", statement)
}

type gormSpanState struct {
	span     trace.Span
	start    time.Time
	parent   context.Context
	previous *gormSpanState
}

func gormBefore(dbSystem, dbName, op string) func(*gorm.DB) {
	return func(db *gorm.DB) {
		if db.Statement == nil || db.Statement.Context == nil {
			return
		}
		parent := db.Statement.Context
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
		state := &gormSpanState{span: span, start: time.Now(), parent: parent}
		if previous, ok := db.Statement.Settings.Load(gormStateKey(db.Statement)); ok {
			state.previous, _ = previous.(*gormSpanState)
		}
		db.Statement.Settings.Store(gormStateKey(db.Statement), state)
		db.Statement.Context = ctx
	}
}

func gormAfter(db *gorm.DB) {
	if db == nil || db.Statement == nil {
		return
	}
	raw, ok := db.Statement.Settings.Load(gormStateKey(db.Statement))
	if !ok {
		return
	}
	state, ok := raw.(*gormSpanState)
	if !ok {
		return
	}
	span := state.span
	defer func() {
		db.Statement.Context = state.parent
		if state.previous == nil {
			db.Statement.Settings.Delete(gormStateKey(db.Statement))
		} else {
			db.Statement.Settings.Store(gormStateKey(db.Statement), state.previous)
		}
		span.End()
	}()

	if db.Statement != nil && db.Statement.SQL.String() != "" {
		span.SetAttributes(dbStatementKey.String(db.Statement.SQL.String()))
	}

	duration := time.Since(state.start)

	if db.Error != nil && !errors.Is(db.Error, gorm.ErrRecordNotFound) {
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
