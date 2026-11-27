package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/tailorg664/flagsmith-guardian/pkg/guardian"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

var degradeAsyncV2 atomic.Bool

func initTracer(ctx context.Context) (*sdktrace.TracerProvider, error) {
	exp, err := otlptracehttp.New(ctx, otlptracehttp.WithInsecure())
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(resource.NewWithAttributes(
			semconv.SchemaURL,
			semconv.ServiceName("checkout-api"),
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

	guard, err := guardian.Start(ctx, guardian.Options{
		ServerKey:       os.Getenv("FLAGSMITH_SERVER_KEY"),
		MgmtToken:       os.Getenv("FLAGSMITH_MGMT_TOKEN"),
		EnvKey:          os.Getenv("FLAGSMITH_ENV_KEY"),
		BaseURL:         os.Getenv("FLAGSMITH_API_URL"),
		RefreshInterval: 2 * time.Second,
		DefaultFlags:    map[string]string{"payment_engine": "legacy_sync"},
		Rules: []guardian.Rule{{
			FlagKey:       "payment_engine",
			TargetVariant: "async_v2",
			Window:        20 * time.Second,
			MinSamples:    10,
			MaxErrorRate:  0.20, // Trip if >20% of async_v2 requests return 500
			MaxAvgLatency: 250 * time.Millisecond,
		}},
	})
	if err != nil {
		log.Fatal(err)
	}

	userIDFromReq := func(r *http.Request) string {
		if id := r.Header.Get("X-User-ID"); id != "" {
			return id
		}
		return r.URL.Query().Get("user")
	}

	checkoutHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		variant := guardian.Variant(r.Context(), "payment_engine")
		w.Header().Set("Content-Type", "application/json")

		if variant == "async_v2" && degradeAsyncV2.Load() {
			time.Sleep(time.Duration(280+rand.IntN(120)) * time.Millisecond)
			if rand.Float64() < 0.45 {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status":  "failed",
					"variant": variant,
					"error":   "upstream async payment worker timeout",
				})
				return
			}
		} else {
			time.Sleep(time.Duration(15+rand.IntN(20)) * time.Millisecond)
		}

		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":  "charged",
			"variant": variant,
		})
	})

	mux := http.NewServeMux()
	mux.Handle("/checkout", guard.Protect("payment_engine", userIDFromReq, checkoutHandler))
	mux.Handle("/guardian/", http.StripPrefix("/guardian", guard.AdminHandler()))

	// Toggle simulated degradation on async_v2 during stress benchmarks
	mux.HandleFunc("/simulate/degrade", func(w http.ResponseWriter, r *http.Request) {
		enabled := r.URL.Query().Get("enabled") == "true"
		degradeAsyncV2.Store(enabled)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"degrade_async_v2": enabled})
	})

	addr := ":8080"
	fmt.Printf("[checkout-api] listening on %s (guarding flag: payment_engine)\n", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}