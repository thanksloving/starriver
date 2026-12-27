// Package otel translates StarRiver execution events to OpenTelemetry spans
// and metrics. Applications own the providers, exporters and their shutdown.
package otel

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/flow"
)

const instrumentation = "github.com/thanksloving/starriver/contrib/otel"

// Adapter is safe to share across runs. All per-span state belongs to the
// returned context and event callback.
type Adapter struct {
	tracer   trace.Tracer
	duration metric.Float64Histogram
	retries  metric.Int64Counter
}

// New uses the global provider for each nil argument. It does not register
// exporters, mutate global providers or install a propagator.
func New(tp trace.TracerProvider, mp metric.MeterProvider) (*Adapter, error) {
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	meter := mp.Meter(instrumentation)
	duration, err := meter.Float64Histogram("starriver.duration", metric.WithUnit("s"),
		metric.WithDescription("Wall time of a workflow, task or attempt"),
		metric.WithExplicitBucketBoundaries(.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 300))
	if err != nil {
		return nil, err
	}
	retries, err := meter.Int64Counter("starriver.retries", metric.WithUnit("{retry}"), metric.WithDescription("Retries scheduled by tasks"))
	if err != nil {
		return nil, err
	}
	return &Adapter{tracer: tp.Tracer(instrumentation), duration: duration, retries: retries}, nil
}

// Start is passed to flow.SetTracer. Incoming OpenTelemetry parents are
// respected and downstream clients can use the component's dc.Context().
func (a *Adapter) Start(ctx context.Context, e starriver.Event) (context.Context, func(starriver.Event, error)) {
	scope := "pipeline"
	attrs := []attribute.KeyValue{
		attribute.String("starriver.pipeline", e.Pipeline),
		attribute.String("starriver.trace_id", e.TraceID),
		attribute.String("starriver.span_id", e.SpanID),
		attribute.String("starriver.request_id", e.RequestID),
	}
	if e.TaskID != "" {
		scope = "task"
		attrs = append(attrs, attribute.String("starriver.task", e.TaskID), attribute.String("starriver.component", e.Component))
	}
	if e.Kind == starriver.EventAttemptStarted {
		scope = "attempt"
		attrs = append(attrs, attribute.Int("starriver.attempt", e.Attempt))
	}
	ctx, span := a.tracer.Start(ctx, "starriver."+scope, trace.WithTimestamp(e.Time), trace.WithAttributes(attrs...))
	return ctx, func(end starriver.Event, err error) {
		if end.Kind == starriver.EventRetryScheduled {
			reason := classify(err)
			span.AddEvent(string(end.Kind), trace.WithTimestamp(end.Time), trace.WithAttributes(
				attribute.Int("starriver.attempt", end.Attempt),
				attribute.Float64("starriver.retry.delay", end.RetryDelay.Seconds()),
				attribute.String("error.type", reason)))
			a.retries.Add(ctx, 1, metric.WithAttributes(attribute.String("starriver.component", e.Component), attribute.String("error.type", reason)))
			return
		}
		defer span.End(trace.WithTimestamp(end.Time))
		status := string(end.PipelineStatus)
		labels := []attribute.KeyValue{attribute.String("starriver.scope", scope)}
		if e.TaskID != "" {
			status = string(end.TaskStatus)
			labels = append(labels, attribute.String("starriver.component", e.Component))
			span.SetAttributes(attribute.Bool("starriver.pass", end.Pass))
		}
		labels = append(labels, attribute.String("starriver.status", status))
		if end.TaskStatus == starriver.TaskStatusFailure || end.PipelineStatus == starriver.PipelineStatusFailure {
			reason := classify(err)
			labels = append(labels, attribute.String("error.type", reason))
			span.SetStatus(codes.Error, reason)
		}
		span.SetAttributes(labels...)
		a.duration.Record(ctx, end.Duration.Seconds(), metric.WithAttributes(labels...))
	}
}

// Classify wrapped causes without exporting exception text, URLs or inputs.
func classify(err error) string {
	var classified starriver.RetryableError
	var timeout interface{ Timeout() bool }
	switch {
	case errors.Is(err, flow.ErrCheckpoint):
		return "checkpoint"
	case errors.Is(err, flow.ErrChildSetup):
		return "child_setup"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	case errors.As(err, &classified):
		if classified.Retryable() {
			return "transient"
		}
		return "permanent"
	default:
		return "component"
	}
}
