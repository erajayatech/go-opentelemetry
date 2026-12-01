// Quickstart creates one synthetic span and shuts down; no server/collector needed.
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	otelutil "github.com/erajayatech/go-opentelemetry/v3"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	tp, err := otelutil.NewTracerProvider(context.Background())
	if err != nil {
		return err
	}
	_, span := otelutil.NewSpan(context.Background(), "quickstart")
	otelutil.AddBusinessAttribute(span, "example.synthetic", "true")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tp.Shutdown(ctx); err != nil {
		return fmt.Errorf("shutdown telemetry: %w", err)
	}
	fmt.Println("quickstart complete")
	return nil
}
