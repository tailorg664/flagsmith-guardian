package guardian

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
)

func TestEvaluateString_HeaderOverrideAndChaosFallback(t *testing.T) {
	c := &Client{
		tracer:    otel.Tracer(tracerName),
		metrics:   newMetricsRecorder(),
		lastKnown: map[string]string{"payment_engine": "async_v2"},
		defaults: map[string]string{
			"payment_engine": "legacy_sync",
			"new_checkout":   "off",
		},
	}

	tests := []struct {
		name           string
		chaosOutage    bool
		overrideHeader string
		flagKey        string
		wantVariant    string
		wantReason     string
	}{
		{
			name:           "header override takes precedence during chaos outage",
			chaosOutage:    true,
			overrideHeader: "payment_engine=canary_v3",
			flagKey:        "payment_engine",
			wantVariant:    "canary_v3",
			wantReason:     "HEADER_OVERRIDE",
		},
		{
			name:           "multiple comma-separated header overrides resolve target flag",
			chaosOutage:    false,
			overrideHeader: "other_flag=true, new_checkout=v2_beta",
			flagKey:        "new_checkout",
			wantVariant:    "v2_beta",
			wantReason:     "HEADER_OVERRIDE",
		},
		{
			name:           "cached flag serves stale cache during chaos outage",
			chaosOutage:    true,
			overrideHeader: "",
			flagKey:        "payment_engine",
			wantVariant:    "async_v2",
			wantReason:     "STALE_CACHE_FALLBACK",
		},
		{
			name:           "uncached flag falls back to static default during chaos outage",
			chaosOutage:    true,
			overrideHeader: "",
			flagKey:        "new_checkout",
			wantVariant:    "off",
			wantReason:     "STATIC_DEFAULT_FALLBACK",
		},
		{
			name:           "unknown flag without default returns empty static fallback",
			chaosOutage:    true,
			overrideHeader: "",
			flagKey:        "unconfigured_flag",
			wantVariant:    "",
			wantReason:     "STATIC_DEFAULT_FALLBACK",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c.SetChaosOutage(tc.chaosOutage)

			var gotVariant, gotReason string
			if tc.overrideHeader != "" {
				req := httptest.NewRequest(http.MethodGet, "/checkout", nil)
				req.Header.Set("X-Flag-Override", tc.overrideHeader)

				handler := OverrideMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					gotVariant, gotReason = c.EvaluateString(r.Context(), tc.flagKey, "user-42")
				}))
				handler.ServeHTTP(httptest.NewRecorder(), req)
			} else {
				gotVariant, gotReason = c.EvaluateString(context.Background(), tc.flagKey, "user-42")
			}

			if gotVariant != tc.wantVariant || gotReason != tc.wantReason {
				t.Fatalf("got (%q, %q), want (%q, %q)", gotVariant, gotReason, tc.wantVariant, tc.wantReason)
			}
		})
	}
}