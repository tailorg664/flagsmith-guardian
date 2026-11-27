package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/tailorg664/flagsmith-guardian/pkg/guardian"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

func initTracer(ctx context.Context) (*sdktrace.TracerProvider, error) {
	exp, err := otlptracehttp.New(ctx, otlptracehttp.WithInsecure())
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(resource.NewWithAttributes(
			semconv.SchemaURL,
			semconv.ServiceName("flagsmith-guardian-smoke"),
		)),
	)
	otel.SetTracerProvider(tp)
	return tp, nil
}

func main() {
	ctx := context.Background()
	tp, err := initTracer(ctx)
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = tp.Shutdown(ctx) }()

	g, err := guardian.New(ctx, guardian.Config{
		ServerKey:       os.Getenv("FLAGSMITH_SERVER_KEY"),
		BaseURL:         os.Getenv("FLAGSMITH_API_URL"),
		DefaultFallback: map[string]string{"payment_engine": "legacy_sync"},
	})
	if err != nil {
		log.Fatal(err)
	}

	// Give local evaluation 1s to fetch initial environment document
	time.Sleep(1 * time.Second)

	for i := 1; i <= 10; i++ {
		userID := fmt.Sprintf("user-%d", i)
		variant, reason := g.EvaluateString(ctx, "payment_engine", userID)
		fmt.Printf("User %-7s -> variant=%-12s reason=%s\n", userID, variant, reason)
	}
}
