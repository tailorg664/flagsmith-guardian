package remediator

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type WebhookEvent struct {
	EventType string `json:"event_type"`
	Data      struct {
		ChangedBy string `json:"changed_by"`
		NewState  struct {
			Enabled bool `json:"enabled"`
			Feature struct {
				Name string `json:"name"`
			} `json:"feature"`
			FeatureStateValue any `json:"feature_state_value"`
		} `json:"new_state"`
	} `json:"data"`
}

// WebhookHandler verifies X-Flagsmith-Signature HMAC-SHA256 headers and records OTel audit spans.
type WebhookHandler struct {
	secret  string
	tracer  trace.Tracer
	onEvent func(WebhookEvent)
}

func NewWebhookHandler(secret string, onEvent func(WebhookEvent)) *WebhookHandler {
	return &WebhookHandler{
		secret:  secret,
		tracer:  otel.Tracer("github.com/tailorg664/flagsmith-guardian/webhook"),
		onEvent: onEvent,
	}
}

func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx, span := h.tracer.Start(r.Context(), "guardian.flagsmith_webhook")
	defer span.End()

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		span.RecordError(err)
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}

	if h.secret != "" {
		sig := r.Header.Get("X-Flagsmith-Signature")
		if !VerifySignature(h.secret, body, sig) {
			span.SetStatus(codes.Error, "invalid HMAC signature")
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
	}

	var evt WebhookEvent
	if err := json.Unmarshal(body, &evt); err != nil {
		span.RecordError(err)
		http.Error(w, "malformed json", http.StatusBadRequest)
		return
	}

	span.SetAttributes(
		attribute.String("flagsmith.event_type", evt.EventType),
		attribute.String("feature_flag.key", evt.Data.NewState.Feature.Name),
		attribute.Bool("feature_flag.enabled", evt.Data.NewState.Enabled),
		attribute.String("flagsmith.changed_by", evt.Data.ChangedBy),
	)

	if h.onEvent != nil {
		_ = ctx
		h.onEvent(evt)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"accepted"}`))
}

// VerifySignature checks an incoming Flagsmith HMAC-SHA256 signature.
func VerifySignature(secret string, payload []byte, signatureHeader string) bool {
	if signatureHeader == "" {
		return false
	}
	cleanSig := strings.TrimPrefix(signatureHeader, "sha256=")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(strings.ToLower(cleanSig)), []byte(expected))
}