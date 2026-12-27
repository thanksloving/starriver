package otel_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/contrib/otel"
	"github.com/thanksloving/starriver/flow"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/registry"
)

type task struct {
	helper.Skeleton
	run func(starriver.DataContext) starriver.Response
}

func (t task) Execute(dc starriver.DataContext, _ any) starriver.Response { return t.run(dc) }

func setup(t *testing.T) (*otel.Adapter, *tracetest.SpanRecorder, *sdkmetric.ManualReader) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() {
		assert.NoError(t, tp.Shutdown(context.Background()))
		assert.NoError(t, mp.Shutdown(context.Background()))
	})
	a, err := otel.New(tp, mp)
	require.NoError(t, err)
	return a, recorder, reader
}

func TestNestedTraceAndMetrics(t *testing.T) {
	a, recorder, reader := setup(t)
	incoming := propagation.MapCarrier{"traceparent": "00-0123456789abcdef0123456789abcdef-1111111111111111-01"}
	propagator := propagation.TraceContext{}
	ctx := propagator.Extract(context.Background(), incoming)
	parent := trace.SpanContextFromContext(ctx)
	require.True(t, parent.IsRemote())
	outgoing := propagation.MapCarrier{}
	registry.Register("Invoke", "", func(id string) starriver.Executable {
		return task{helper.NewSkeleton(id), func(dc starriver.DataContext) starriver.Response {
			if starriver.Attempt(dc) == 1 {
				return helper.NewErrorResponse(starriver.Transient(errors.New("token=secret")))
			}
			propagator.Inject(dc.Context(), outgoing)
			return helper.NewSuccessResponse()
		}}
	})
	conf, err := flow.LoadPipelineByYamlStrict(`
name: root
pipeline:
  - task: request
    name: SubPipeline
    config:
      params:
        - name: PipelineConf
          type: literal
          literal:
            name: nested
            pipeline:
              - task: call
                name: Invoke
                config: {retry: {max_retries: 1, initial_delay: 1ms}}
`)
	require.NoError(t, err)
	p, err := flow.NewPipeline(*conf)
	require.NoError(t, err)
	var events []starriver.Event
	dc := flow.NewDataContext(ctx, p, nil, flow.SetRequestID("opaque-order-23"), flow.SetTracer(a.Start), flow.SetObserver(func(e starriver.Event) { events = append(events, e) }))
	require.NoError(t, p.Run(dc).Error)
	ended := recorder.Ended()
	require.Len(t, ended, 7)
	require.Len(t, recorder.Started(), len(ended))
	byID := map[string]sdktrace.ReadOnlySpan{}
	var attempts, retries, failures int
	for _, s := range ended {
		assert.Equal(t, parent.TraceID(), s.SpanContext().TraceID())
		attrs := attribute.NewSet(s.Attributes()...)
		id, _ := attrs.Value("starriver.span_id")
		byID[id.AsString()] = s
		assert.NotContains(t, fmt.Sprint(s.Attributes(), s.Events(), s.Status()), "token=secret")
		if s.Name() == "starriver.attempt" {
			attempts++
		}
		if s.Status().Code == codes.Error {
			failures++
			assert.Equal(t, "transient", s.Status().Description)
		}
		for _, event := range s.Events() {
			assert.Equal(t, "retry.scheduled", event.Name)
			retries++
		}
	}
	assert.Equal(t, 3, attempts)
	assert.Equal(t, 1, retries)
	assert.Equal(t, 1, failures)
	for _, e := range events {
		s := byID[e.SpanID]
		require.NotNil(t, s)
		expected := parent.SpanID()
		if e.ParentSpanID != "" {
			expected = byID[e.ParentSpanID].SpanContext().SpanID()
		}
		assert.Equal(t, expected, s.Parent().SpanID())
		if strings.HasSuffix(string(e.Kind), ".finished") {
			assert.Equal(t, e.Duration, s.EndTime().Sub(s.StartTime()))
		}
		if e.TaskID == "call" && e.Kind == starriver.EventAttemptFinished && e.Attempt == 2 {
			assert.Contains(t, outgoing["traceparent"], s.SpanContext().SpanID().String())
		}
	}
	var metrics metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &metrics))
	var durations uint64
	var scheduled int64
	for _, scope := range metrics.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch m.Name {
			case "starriver.duration":
				assert.Equal(t, "s", m.Unit)
				for _, point := range m.Data.(metricdata.Histogram[float64]).DataPoints {
					durations += point.Count
					for _, v := range point.Attributes.ToSlice() {
						assert.Contains(t, []attribute.Key{"starriver.scope", "starriver.component", "starriver.status", "error.type"}, v.Key)
					}
				}
			case "starriver.retries":
				for _, point := range m.Data.(metricdata.Sum[int64]).DataPoints {
					scheduled += point.Value
				}
			}
		}
	}
	assert.EqualValues(t, 7, durations)
	assert.EqualValues(t, 1, scheduled)
}

func TestFailureTypes(t *testing.T) {
	for kind, cause := range map[string]error{
		"component":   errors.New("sensitive"),
		"timeout":     context.DeadlineExceeded,
		"canceled":    context.Canceled,
		"checkpoint":  flow.ErrCheckpoint,
		"child_setup": flow.ErrChildSetup,
		"permanent":   starriver.Permanent(errors.New("sensitive")),
	} {
		t.Run(kind, func(t *testing.T) {
			a, recorder, _ := setup(t)
			registry.Register("Failed", "", func(id string) starriver.Executable {
				return task{helper.NewSkeleton(id), func(starriver.DataContext) starriver.Response {
					return helper.NewErrorResponse(fmt.Errorf("sensitive: %w", cause))
				}}
			})
			conf, err := flow.LoadPipelineByYaml("pipeline: [{task: failed, name: Failed}]")
			require.NoError(t, err)
			p, err := flow.NewPipeline(*conf)
			require.NoError(t, err)
			require.Error(t, p.Run(flow.NewDataContext(context.Background(), p, nil, flow.SetTracer(a.Start))).Error)
			require.Len(t, recorder.Ended(), 3)
			for _, s := range recorder.Ended() {
				assert.Equal(t, codes.Error, s.Status().Code)
				assert.Equal(t, kind, s.Status().Description)
			}
		})
	}
}
