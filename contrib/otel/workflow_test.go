package otel_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/flow"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/history"
	"github.com/thanksloving/starriver/registry"
	"github.com/thanksloving/starriver/visualize"
)

func TestDurableParallelTraceAndReport(t *testing.T) {
	a, recorder, _ := setup(t)
	pc, err := flow.LoadPipelineByYamlStrict(`
name: order
result: [Results]
pipeline:
  - task: batch
    name: Loop
    config:
      retry: {max_retries: 1}
      params:
        - {name: Items, type: literal, literal: [A, B, C]}
        - {name: Parallelism, type: literal, literal: 3}
        - name: PipelineConf
          type: literal
          literal:
            name: receipt
            result: [Result]
            pipeline:
              - task: render
                name: SubPipeline
                config:
                  params:
                    - name: InputData
                      type: mapping
                      mapping: {id: {type: variable, variable: loop_item}}
                    - name: PipelineConf
                      type: literal
                      literal:
                        name: final
                        result: [invoice]
                        pipeline: [{task: issue, name: IssueReceipt}]
`)
	require.NoError(t, err)
	var calls [3]atomic.Int32
	var blocked atomic.Bool
	registry.Register("IssueReceipt", "", func(id string) starriver.Executable {
		return task{helper.NewSkeleton(id), func(dc starriver.DataContext) starriver.Response {
			item, _ := dc.Get("id")
			i := int(item.(string)[0] - 'A')
			calls[i].Add(1)
			assert.True(t, trace.SpanContextFromContext(dc.Context()).IsValid())
			if i == 0 && starriver.Attempt(dc) == 1 {
				return helper.NewErrorResponse(starriver.Transient(errors.New("temporary-sensitive-error")))
			}
			if i == 1 && !blocked.Swap(true) {
				return helper.NewBlockedResponse()
			}
			return helper.NewSuccessDataResponse(map[string]any{"invoice": fmt.Sprintf("private-%v", item)})
		}}
	})
	dir := t.TempDir()
	store, err := history.Open(dir)
	require.NoError(t, err)
	ctx := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier{"traceparent": "00-1234567890abcdef0123456789abcdef-1111111111111111-01"})
	first := store.Run(ctx, "trace-1", *pc, nil, flow.SetTracer(a.Start))
	require.NoError(t, first.Error)
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status)
	store, err = history.Open(dir)
	require.NoError(t, err)
	resumed := store.Resume(ctx, "trace-1", *pc, nil, flow.SetTracer(a.Start))
	require.NoError(t, resumed.Error)
	require.Equal(t, starriver.PipelineStatusSuccess, resumed.Status)
	for i, want := range []int32{2, 2, 1} {
		assert.Equal(t, want, calls[i].Load())
	}
	assert.JSONEq(t, `{"Results":[{"Result":{"invoice":"private-A"}},{"Result":{"invoice":"private-B"}},{"Result":{"invoice":"private-C"}}]}`, asJSON(t, resumed.Data))
	record, err := store.Get("trace-1")
	require.NoError(t, err)
	spans := map[string]trace.SpanID{}
	require.Len(t, recorder.Ended(), len(recorder.Started()))
	for _, s := range recorder.Ended() {
		attrs := attribute.NewSet(s.Attributes()...)
		id, _ := attrs.Value("starriver.span_id")
		spans[id.AsString()] = s.SpanContext().SpanID()
		assert.Equal(t, trace.SpanContextFromContext(ctx).TraceID(), s.SpanContext().TraceID())
	}
	parentIDs := map[string]string{}
	for _, e := range record.Events {
		assert.Equal(t, "trace-1", e.TraceID)
		assert.Contains(t, spans, e.SpanID)
		parentIDs[e.SpanID] = e.ParentSpanID
	}
	assert.Len(t, spans, len(parentIDs))
	for _, s := range recorder.Ended() {
		attrs := attribute.NewSet(s.Attributes()...)
		id, _ := attrs.Value("starriver.span_id")
		if parent := parentIDs[id.AsString()]; parent != "" {
			assert.Equal(t, spans[parent], s.Parent().SpanID())
		}
	}
	var report bytes.Buffer
	require.NoError(t, visualize.WriteHTML(&report, starriver.PipelineConf{}, record.Events))
	html := report.String()
	assert.Contains(t, html, `"Sessions":2`)
	assert.Contains(t, html, `"Retries":1`)
	assert.NotContains(t, html, "private-")
	assert.NotContains(t, html, "temporary-sensitive-error")
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func TestRecoveredFailureKeepsTraceCategory(t *testing.T) {
	for kind, cause := range map[string]error{
		"permanent": starriver.Permanent(errors.New("rejected")),
		"transient": starriver.Transient(errors.New("upstream")),
		"timeout":   context.DeadlineExceeded,
		"canceled":  context.Canceled,
	} {
		t.Run(kind, func(t *testing.T) {
			a, recorder, _ := setup(t)
			var badOutput atomic.Bool
			badOutput.Store(true)
			committed := make(chan struct{})
			registry.Register("PriorFailure", "", func(id string) starriver.Executable {
				return task{helper.NewSkeleton(id), func(starriver.DataContext) starriver.Response {
					return helper.NewErrorResponse(fmt.Errorf("prior: %w", cause))
				}}
			})
			registry.Register("SaveOnce", "", func(id string) starriver.Executable {
				return task{helper.NewSkeleton(id), func(dc starriver.DataContext) starriver.Response {
					if badOutput.Swap(false) {
						select {
						case <-committed:
						case <-dc.Done():
							return helper.NewErrorResponse(dc.Err())
						}
						return helper.NewSuccessDataResponse(map[string]any{"invalid": make(chan int)})
					}
					return helper.NewSuccessResponse()
				}}
			})
			pc, err := flow.LoadPipelineByYamlStrict(`
name: resume-error
pipeline:
  - {task: start, name: "@any"}
  - {task: fail, name: PriorFailure, depends: [{task: start}]}
  - {task: skip, name: TestNode, depends: [{task: fail}]}
  - {task: save, name: SaveOnce, depends: [{task: start}]}
`)
			require.NoError(t, err)
			store, err := history.Open(t.TempDir())
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r := store.Run(ctx, "recovery", *pc, nil, flow.SetObserver(func(e starriver.Event) {
				if e.Kind == starriver.EventTaskFinished && e.TaskID == "skip" {
					close(committed)
				}
			}))
			require.ErrorIs(t, r.Error, flow.ErrCheckpoint)
			r = store.Resume(ctx, "recovery", *pc, nil, flow.SetTracer(a.Start))
			require.ErrorContains(t, r.Error, "prior:")
			spans := recorder.Ended()
			require.NotEmpty(t, spans)
			last := spans[len(spans)-1]
			assert.Equal(t, "starriver.pipeline", last.Name())
			assert.Equal(t, kind, last.Status().Description)
		})
	}
}
