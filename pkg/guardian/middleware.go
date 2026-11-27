package guardian

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type activeVariantCtxKey struct{}

// Variant retrieves the resolved flag variant inside any handler wrapped by Guard.Protect.
func Variant(ctx context.Context, flagKey string) string {
	if m, ok := ctx.Value(activeVariantCtxKey{}).(map[string]string); ok {
		return m[flagKey]
	}
	return ""
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Protect evaluates flagKey for the incoming request, injects the variant into context,
// records latency/HTTP status, and triggers Flagsmith auto-remediation if SLOs breach.
func (g *Guard) Protect(flagKey string, userIDFn func(*http.Request) string, next http.Handler) http.Handler {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userID := "anonymous"
		if userIDFn != nil {
			if id := userIDFn(r); id != "" {
				userID = id
			}
		}

		variant, reason := g.client.EvaluateString(r.Context(), flagKey, userID)

		// Attach variant metadata to active OTel span & response headers for easy debugging
		span := trace.SpanFromContext(r.Context())
		span.SetAttributes(
			attribute.String("feature_flag.key", flagKey),
			attribute.String("feature_flag.variant", variant),
			attribute.String("feature_flag.evaluation_reason", reason),
		)
		w.Header().Set("X-Flag-Variant", variant)
		w.Header().Set("X-Flag-Reason", reason)

		variants := map[string]string{flagKey: variant}
		ctx := context.WithValue(r.Context(), activeVariantCtxKey{}, variants)

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rec, r.WithContext(ctx))
		elapsed := time.Since(start)

		if eng, ok := g.engines[flagKey]; ok {
			isErr := rec.status >= 500
			eng.Observe(ctx, variant, elapsed, isErr)
		}
	})

	return OverrideMiddleware(handler)
}

// AdminHandler exposes /stats and /chaos endpoints for local inspection & CLI benchmarking.
func (g *Guard) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.Stats())
	})
	mux.HandleFunc("/chaos", func(w http.ResponseWriter, r *http.Request) {
		down := r.URL.Query().Get("outage") == "true"
		g.client.SetChaosOutage(down)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"chaos_outage": down})
	})
	return mux
}