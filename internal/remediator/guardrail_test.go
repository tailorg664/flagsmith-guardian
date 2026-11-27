package remediator

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestEngine_TripsOnErrorRateAndDisablesFlag(t *testing.T) {
	var patched atomic.Bool

	// Mock Flagsmith Management API
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/projects/":
			_, _ = w.Write([]byte(`{"results":[{"id":1,"name":"CheckoutApp"}]}`))
		case "/api/v1/projects/1/features/":
			_, _ = w.Write([]byte(`{"results":[{"id":10,"name":"payment_engine"}]}`))
		case "/api/v1/environments/env-123/featurestates/":
			_, _ = w.Write([]byte(`{"results":[{"id":99,"feature":10,"enabled":true}]}`))
		case "/api/v1/environments/env-123/featurestates/99/":
			if r.Method == http.MethodPatch {
				patched.Store(true)
			}
			_, _ = w.Write([]byte(`{"id":99,"enabled":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	admin := NewAdminClient(srv.URL+"/api/v1/", "mgmt-token", "env-123")
	eng := NewEngine(admin, SLORule{
		FlagKey:       "payment_engine",
		TargetVariant: "async_v2",
		Window:        10 * time.Second,
		MinSamples:    5,
		MaxErrorRate:  0.20,
	})

	ctx := context.Background()

	// Healthy control samples should never trip the guardrail
	for i := 0; i < 10; i++ {
		if eng.Observe(ctx, "legacy_sync", 20*time.Millisecond, true) {
			t.Fatal("control variant should not trip TargetVariant=async_v2 rule")
		}
	}

	// Feed 4 healthy + 2 failing samples for async_v2 (33% error rate > 20%)
	for i := 0; i < 4; i++ {
		eng.Observe(ctx, "async_v2", 25*time.Millisecond, false)
	}
	eng.Observe(ctx, "async_v2", 25*time.Millisecond, true)
	tripped := eng.Observe(ctx, "async_v2", 25*time.Millisecond, true)

	if !tripped {
		t.Fatal("expected guardrail to trip once error rate exceeded 20%")
	}

	// Wait briefly for async DisableFeature goroutine
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) && !patched.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	if !patched.Load() {
		t.Fatal("expected PATCH call to disable featurestate in Flagsmith")
	}
}

func TestWebhookHandler_HMACVerification(t *testing.T) {
	secret := "super-secret-webhook-key"
	payload := []byte(`{"event_type":"FLAG_UPDATED","data":{"changed_by":"gaurav","new_state":{"enabled":false,"feature":{"name":"payment_engine"}}}}`)

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	validSig := hex.EncodeToString(mac.Sum(nil))

	var received WebhookEvent
	h := NewWebhookHandler(secret, func(e WebhookEvent) {
		received = e
	})

	// 1. Invalid signature -> 401
	badReq := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(payload))
	badReq.Header.Set("X-Flagsmith-Signature", "deadbeef")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad signature, got %d", badRec.Code)
	}

	// 2. Valid signature -> 200 and parsed event
	goodReq := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(payload))
	goodReq.Header.Set("X-Flagsmith-Signature", validSig)
	goodRec := httptest.NewRecorder()
	h.ServeHTTP(goodRec, goodReq)
	if goodRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid signature, got %d", goodRec.Code)
	}
	if received.Data.NewState.Feature.Name != "payment_engine" || received.Data.NewState.Enabled {
		t.Fatalf("unexpected parsed webhook event: %+v", received)
	}
}