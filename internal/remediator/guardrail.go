package remediator

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type SLORule struct {
	FlagKey       string
	TargetVariant string // e.g. "async_v2" (leave empty to guard all non-control variants)
	Window        time.Duration
	MinSamples    int
	MaxErrorRate  float64       // e.g. 0.15 = 15%
	MaxAvgLatency time.Duration // e.g. 250ms
}

type sample struct {
	ts       time.Time
	duration time.Duration
	isError  bool
}

type VariantStats struct {
	Variant    string
	Samples    int
	ErrorRate  float64
	AvgLatency time.Duration
	Tripped    bool
}

type Engine struct {
	admin     *AdminClient
	rule      SLORule
	tracer    trace.Tracer
	mu        sync.Mutex
	history   map[string][]sample
	tripped   bool
	trippedAt time.Time
}

func NewEngine(admin *AdminClient, rule SLORule) *Engine {
	if rule.Window == 0 {
		rule.Window = 15 * time.Second
	}
	if rule.MinSamples == 0 {
		rule.MinSamples = 10
	}
	return &Engine{
		admin:   admin,
		rule:    rule,
		tracer:  otel.Tracer("github.com/tailorg664/flagsmith-guardian/remediator"),
		history: make(map[string][]sample),
	}
}

// Observe records the outcome of a request bucketed by flag variant and evaluates SLOs.
func (e *Engine) Observe(ctx context.Context, variant string, duration time.Duration, isError bool) bool {
	now := time.Now()
	e.mu.Lock()
	cutoff := now.Add(-e.rule.Window)
	existing := e.history[variant]
	pruned := existing[:0]
	for _, s := range existing {
		if s.ts.After(cutoff) {
			pruned = append(pruned, s)
		}
	}
	pruned = append(pruned, sample{ts: now, duration: duration, isError: isError})
	e.history[variant] = pruned

	if e.tripped {
		e.mu.Unlock()
		return true
	}

	if e.rule.TargetVariant != "" && variant != e.rule.TargetVariant {
		e.mu.Unlock()
		return false
	}

	if len(pruned) < e.rule.MinSamples {
		e.mu.Unlock()
		return false
	}

	var errCount int
	var totalDur time.Duration
	for _, s := range pruned {
		if s.isError {
			errCount++
		}
		totalDur += s.duration
	}

	errRate := float64(errCount) / float64(len(pruned))
	avgLat := totalDur / time.Duration(len(pruned))

	breached := (e.rule.MaxErrorRate > 0 && errRate > e.rule.MaxErrorRate) ||
		(e.rule.MaxAvgLatency > 0 && avgLat > e.rule.MaxAvgLatency)

	if !breached {
		e.mu.Unlock()
		return false
	}

	e.tripped = true
	e.trippedAt = now
	e.mu.Unlock()

	go e.triggerRollback(variant, len(pruned), errRate, avgLat)
	return true
}

func (e *Engine) triggerRollback(variant string, samples int, errRate float64, avgLat time.Duration) {
	ctx, span := e.tracer.Start(context.Background(), "guardian.auto_remediation",
		trace.WithAttributes(
			attribute.String("feature_flag.key", e.rule.FlagKey),
			attribute.String("feature_flag.variant", variant),
			attribute.Int("guardian.window_samples", samples),
			attribute.Float64("guardian.error_rate", errRate),
			attribute.Int64("guardian.avg_latency_ms", avgLat.Milliseconds()),
			attribute.Bool("flag.auto_remediated", true),
		),
	)
	defer span.End()

	fmt.Printf("\n[GUARDRAIL TRIPPED] flag=%s variant=%s samples=%d err_rate=%.1f%% avg_lat=%s -> disabling flag in Flagsmith...\n",
		e.rule.FlagKey, variant, samples, errRate*100, avgLat.Round(time.Millisecond))

	if err := e.admin.DisableFeature(ctx, e.rule.FlagKey); err != nil {
		span.RecordError(err)
		fmt.Printf("[GUARDRAIL ERROR] failed to disable flag: %v\n", err)
		return
	}
	fmt.Printf("[AUTO-REMEDIATED] flag=%s is now DISABLED in Flagsmith!\n\n", e.rule.FlagKey)
}

// Snapshot returns current sliding-window metrics per variant for CLI/HTTP status inspection.
func (e *Engine) Snapshot() []VariantStats {
	now := time.Now()
	cutoff := now.Add(-e.rule.Window)

	e.mu.Lock()
	defer e.mu.Unlock()

	var stats []VariantStats
	for variant, list := range e.history {
		var count, errs int
		var dur time.Duration
		for _, s := range list {
			if s.ts.After(cutoff) {
				count++
				if s.isError {
					errs++
				}
				dur += s.duration
			}
		}
		var errRate float64
		var avgLat time.Duration
		if count > 0 {
			errRate = float64(errs) / float64(count)
			avgLat = dur / time.Duration(count)
		}
		stats = append(stats, VariantStats{
			Variant:    variant,
			Samples:    count,
			ErrorRate:  errRate,
			AvgLatency: avgLat,
			Tripped:    e.tripped && (e.rule.TargetVariant == "" || e.rule.TargetVariant == variant),
		})
	}
	return stats
}
