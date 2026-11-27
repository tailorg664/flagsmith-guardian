package guardian

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type metricsRecorder struct {
	evalCounter  metric.Int64Counter
	evalDuration metric.Float64Histogram
}

func newMetricsRecorder() *metricsRecorder {
	meter := otel.Meter(tracerName)

	counter, _ := meter.Int64Counter(
		"guardian.evaluations.total",
		metric.WithDescription("Total feature flag evaluations handled by flagsmith-guardian"),
		metric.WithUnit("{evaluation}"),
	)

	hist, _ := meter.Float64Histogram(
		"guardian.evaluation.duration",
		metric.WithDescription("Latency of feature flag evaluations in milliseconds"),
		metric.WithUnit("ms"),
	)

	return &metricsRecorder{
		evalCounter:  counter,
		evalDuration: hist,
	}
}

func (m *metricsRecorder) record(ctx context.Context, flagKey, variant, reason string, elapsed time.Duration) {
	if m == nil {
		return
	}
	attrs := metric.WithAttributes(
		attribute.String("feature_flag.key", flagKey),
		attribute.String("feature_flag.variant", variant),
		attribute.String("feature_flag.evaluation_reason", reason),
	)
	if m.evalCounter != nil {
		m.evalCounter.Add(ctx, 1, attrs)
	}
	if m.evalDuration != nil {
		m.evalDuration.Record(ctx, float64(elapsed.Microseconds())/1000.0, attrs)
	}
}