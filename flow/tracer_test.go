package flow

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

func TestTracer_PropagatesAndCoexistsWithObserver(t *testing.T) {
	type key struct{}
	var observed, traced []starriver.Event
	var contexts []string
	transient := errors.New("retry me")
	registerTask("ReadTrace", func(dc starriver.DataContext) starriver.Response {
		trace, ok := TraceFromContext(dc)
		assert.True(t, ok)
		assert.Equal(t, trace.SpanID, dc.Context().Value(key{}))
		if starriver.Attempt(dc) == 1 {
			return helper.NewErrorResponse(transient)
		}
		return helper.NewSuccessResponse()
	})
	p := buildConfig(t, parseConfig(t, `
name: trace
pipeline:
  - task: read
    name: ReadTrace
    config: {retry: {max_retries: 1}}
`))
	start := func(ctx context.Context, e starriver.Event) (context.Context, func(starriver.Event, error)) {
		if e.ParentSpanID != "" {
			assert.Equal(t, e.ParentSpanID, ctx.Value(key{}))
		} else {
			assert.Equal(t, "incoming", ctx.Value(key{}))
		}
		contexts = append(contexts, e.SpanID)
		return context.WithValue(ctx, key{}, e.SpanID), func(end starriver.Event, err error) {
			assert.Equal(t, e.SpanID, end.SpanID)
			if end.Error != "" {
				assert.ErrorIs(t, err, transient)
			}
			traced = append(traced, end)
		}
	}
	dc := NewDataContext(context.WithValue(context.Background(), key{}, "incoming"), p, nil, SetTracer(start), SetObserver(func(e starriver.Event) { observed = append(observed, e) }))
	require.NoError(t, p.Run(dc).Error)
	assert.Len(t, contexts, 4)
	assert.Len(t, observed, 9)
	assert.Equal(t, []starriver.EventKind{starriver.EventAttemptFinished, starriver.EventRetryScheduled, starriver.EventAttemptFinished, starriver.EventTaskFinished, starriver.EventPipelineFinished}, eventKinds(traced))
}

func TestTracer_PanicAndNilDoNotAffectExecution(t *testing.T) {
	var count atomic.Int32
	p := buildConfig(t, parseConfig(t, `pipeline: [{task: noop, name: "@any"}]`))
	dc := NewDataContext(context.Background(), p, nil, SetTracer(func(ctx context.Context, e starriver.Event) (context.Context, func(starriver.Event, error)) {
		count.Add(1)
		if e.Kind == starriver.EventTaskStarted {
			panic("start")
		}
		return nil, func(starriver.Event, error) { panic("end") }
	}))
	require.NoError(t, p.Run(dc).Error)
	assert.EqualValues(t, 3, count.Load())
}

func TestTracer_CannotDetachComponentFromCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	registerTask("TraceDeadline", func(dc starriver.DataContext) starriver.Response {
		_, ok := dc.Deadline()
		assert.True(t, ok)
		cancel()
		assert.ErrorIs(t, dc.Err(), context.Canceled)
		return helper.NewSuccessResponse()
	})
	p := buildConfig(t, parseConfig(t, `pipeline: [{task: read, name: TraceDeadline}]`))
	dc := NewDataContext(ctx, p, nil, SetTracer(func(context.Context, starriver.Event) (context.Context, func(starriver.Event, error)) {
		return context.Background(), nil
	}))
	assert.ErrorIs(t, p.Run(dc).Error, context.Canceled)
}
