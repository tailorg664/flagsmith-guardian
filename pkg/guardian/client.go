package guardian

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	flagsmith "github.com/Flagsmith/flagsmith-go-client/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const tracerName = "github.com/tailorg664/flagsmith-guardian"

type Config struct {
	ServerKey       string
	BaseURL         string
	RefreshInterval time.Duration
	DefaultFallback map[string]string
}

type Client struct {
	fs        *flagsmith.Client
	tracer    trace.Tracer
	metrics *metricsRecorder
	mu        sync.RWMutex
	lastKnown map[string]string
	defaults  map[string]string
	chaosDown atomic.Bool
	
}

func New(ctx context.Context, cfg Config) (*Client, error) {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "http://localhost:8000/api/v1/"
	}
	if cfg.RefreshInterval == 0 {
		cfg.RefreshInterval = 5 * time.Second
	}
	if cfg.DefaultFallback == nil {
		cfg.DefaultFallback = make(map[string]string)
	}
	g := &Client{
		tracer:    otel.Tracer(tracerName),
		metrics: newMetricsRecorder(),
		lastKnown: make(map[string]string),
		defaults:  cfg.DefaultFallback,
	}
	fsClient := flagsmith.NewClient(cfg.ServerKey,
		flagsmith.WithBaseURL(cfg.BaseURL),
		flagsmith.WithLocalEvaluation(ctx),
		flagsmith.WithEnvironmentRefreshInterval(cfg.RefreshInterval),
		flagsmith.WithErrorHandler(func(err *flagsmith.FlagsmithAPIError) {
			fmt.Printf("[guardian] flagsmith sync warning: %v\n", err)
		}),
	)
	g.fs = fsClient
	return g, nil

}

// SetChaosOutage simulates a Flagsmith control-plane outage for resilience testing.
func (c *Client) SetChaosOutage(down bool) {
	c.chaosDown.Store(down)
}

func (c *Client) finishEval(ctx context.Context, start time.Time, flagKey, val, reason string) (string, string) {
	c.metrics.record(ctx, flagKey, val, reason, time.Since(start))
	return val, reason
}

// EvaluateString resolves a multivariate/string flag for a user ID and records OTel telemetry.
func (c *Client) EvaluateString(ctx context.Context, flagKey, userID string) (string, string) {
	start := time.Now()
	ctx, span := c.tracer.Start(ctx, "feature_flag.evaluate",
		trace.WithAttributes(
			attribute.String("feature_flag.key", flagKey),
			attribute.String("feature_flag.provider_name", "flagsmith"),
			attribute.String("enduser.id", userID),
		),
	)
	defer span.End()
	// 1. Check for context override (injected by X-Flag-Override HTTP middleware)
	if overrideVal, ok := OverrideFromContext(ctx, flagKey); ok {
		span.SetAttributes(
			attribute.String("feature_flag.variant", overrideVal),
			attribute.String("feature_flag.evaluation_reason", "HEADER_OVERRIDE"),
		)
		return c.finishEval(ctx, start, flagKey, overrideVal, "HEADER_OVERRIDE")
	}
	// 2. Simulated chaos outage -> serve stale cache or static default
	if c.chaosDown.Load() {
		val, reason := c.fallback(flagKey)
		span.SetStatus(codes.Ok, "served from fallback during chaos outage")
		span.SetAttributes(
			attribute.String("feature_flag.variant", val),
			attribute.String("feature_flag.evaluation_reason", reason),
			attribute.Bool("guardian.chaos_outage", true),
		)
		return c.finishEval(ctx, start, flagKey, val, reason)
	}
	// 3. Evaluate via Flagsmith Local Evaluation Engine
	flags, err := c.fs.GetIdentityFlags(ctx, userID, nil)
	if err != nil {
		val, reason := c.fallback(flagKey)
		span.RecordError(err)
		span.SetAttributes(
			attribute.String("feature_flag.variant", val),
			attribute.String("feature_flag.evaluation_reason", reason),
		)
		return c.finishEval(ctx, start, flagKey, val, reason)
	}
	enabled, err := flags.IsFeatureEnabled(flagKey)
	if err != nil || !enabled {
		val := c.defaults[flagKey]
		span.SetAttributes(
			attribute.String("feature_flag.variant", val),
			attribute.String("feature_flag.evaluation_reason", "DISABLED_DEFAULT"),
		)
		return c.finishEval(ctx, start, flagKey, val, "DISABLED_DEFAULT")	}

	rawVal, err := flags.GetFeatureValue(flagKey)
	if err != nil || rawVal == nil {
		val, reason := c.fallback(flagKey)
		span.SetAttributes(
			attribute.String("feature_flag.variant", val),
			attribute.String("feature_flag.evaluation_reason", reason),
		)
		return c.finishEval(ctx, start, flagKey, val, reason)
	}

	val := fmt.Sprintf("%v", rawVal)
	c.mu.Lock()
	c.lastKnown[flagKey] = val
	c.mu.Unlock()

	span.SetAttributes(
		attribute.String("feature_flag.variant", val),
		attribute.String("feature_flag.evaluation_reason", "TARGETING_MATCH"),
	)
	return c.finishEval(ctx, start, flagKey, val, "TARGETING_MATCH")
}
func (c *Client) fallback(flagKey string) (string, string) {
	c.mu.RLock()
	cached, ok := c.lastKnown[flagKey]
	c.mu.RUnlock()
	if ok && cached != "" {
		return cached, "STALE_CACHE_FALLBACK"
	}
	return c.defaults[flagKey], "STATIC_DEFAULT_FALLBACK"
}
