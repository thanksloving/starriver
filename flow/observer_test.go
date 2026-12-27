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

func eventKinds(events []starriver.Event) []starriver.EventKind {
	kinds := make([]starriver.EventKind, len(events))
	for i, e := range events {
		kinds[i] = e.Kind
	}
	return kinds
}

func TestObserver_SuccessfulRun(t *testing.T) {
	var events []starriver.Event
	var seen starriver.TraceContext
	registerTask("ObserveRead", func(dc starriver.DataContext) starriver.Response {
		seen, _ = TraceFromContext(dc.Context())
		return helper.NewSuccessDataResponse(map[string]any{"record": "ready"})
	})
	pc := parseConfig(t, `
name: orders
result: [record]
pipeline: [{task: read, name: ObserveRead}]
`)
	p := buildConfig(t, pc)
	dc := NewDataContext(context.Background(), p, nil, SetRequestID("request-1"),
		SetObserver(func(e starriver.Event) { events = append(events, e) }))
	before := time.Now()
	r := p.Run(dc)
	require.NoError(t, r.Error)
	assert.Equal(t, "ready", r.Data["record"])
	require.Equal(t, []starriver.EventKind{
		starriver.EventPipelineStarted, starriver.EventTaskStarted, starriver.EventAttemptStarted,
		starriver.EventAttemptFinished, starriver.EventTaskFinished, starriver.EventPipelineFinished,
	}, eventKinds(events))
	for _, event := range events {
		assert.Equal(t, "request-1", event.TraceID)
		assert.Equal(t, "orders#request-1", event.RequestID)
		assert.Equal(t, "orders", event.Pipeline)
		assert.NotEmpty(t, event.SpanID)
		assert.False(t, event.Time.Before(before))
	}
	for i := 0; i < 3; i++ {
		start, end := events[i], events[5-i]
		assert.Equal(t, start.TraceContext, end.TraceContext)
		assert.Equal(t, end.Time.Sub(start.Time), end.Duration)
		assert.Positive(t, end.Duration)
		if i > 0 {
			assert.Equal(t, events[i-1].SpanID, start.ParentSpanID)
			assert.NotEqual(t, start.SpanID, start.ParentSpanID)
			assert.Equal(t, "read", end.TaskID)
			assert.Equal(t, "ObserveRead", end.Component)
			assert.Equal(t, starriver.TaskStatusSuccess, end.TaskStatus)
			assert.True(t, end.Pass)
			assert.Equal(t, 1, end.Attempt)
		}
	}
	assert.Empty(t, events[0].ParentSpanID)
	assert.Equal(t, seen, events[2].TraceContext)
	assert.Equal(t, r.Status, events[5].PipelineStatus)
}

func TestObserver_RetrySeparatesWaitFromAttemptDurations(t *testing.T) {
	registerTask("ObserveFlaky", func(dc starriver.DataContext) starriver.Response {
		if starriver.Attempt(dc) == 1 {
			return helper.NewErrorResponse(errors.New("upstream busy"))
		}
		return helper.NewSuccessResponse()
	})
	p := buildConfig(t, parseConfig(t, `
pipeline:
  - task: lookup
    name: ObserveFlaky
    config: {retry: {max_retries: 1, initial_delay: 15ms}}
`))
	var events []starriver.Event
	result := p.Run(NewDataContext(context.Background(), p, nil, SetObserver(func(e starriver.Event) {
		events = append(events, e)
	})))
	require.NoError(t, result.Error)
	require.Equal(t, []starriver.EventKind{
		starriver.EventPipelineStarted, starriver.EventTaskStarted,
		starriver.EventAttemptStarted, starriver.EventAttemptFinished, starriver.EventRetryScheduled,
		starriver.EventAttemptStarted, starriver.EventAttemptFinished, starriver.EventTaskFinished,
		starriver.EventPipelineFinished,
	}, eventKinds(events))
	first, retry, second, final := events[3], events[4], events[6], events[7]
	assert.Equal(t, starriver.TaskStatusFailure, first.TaskStatus)
	assert.Equal(t, "upstream busy", first.Error)
	assert.Equal(t, first.Error, retry.Error)
	assert.Equal(t, 1, retry.Attempt)
	assert.Equal(t, 15*time.Millisecond, retry.RetryDelay)
	assert.Equal(t, final.SpanID, retry.SpanID)
	assert.Equal(t, final.SpanID, first.ParentSpanID)
	assert.Equal(t, final.SpanID, second.ParentSpanID)
	assert.NotEqual(t, first.SpanID, second.SpanID)
	assert.Equal(t, 2, second.Attempt)
	assert.Equal(t, 2, final.Attempt)
	assert.Empty(t, final.Error)
	assert.GreaterOrEqual(t, final.Duration, first.Duration+retry.RetryDelay+second.Duration)
}

func TestObserver_PanicsAreIsolated(t *testing.T) {
	registerTask("RunDespiteObserver", func(dc starriver.DataContext) starriver.Response {
		if starriver.Attempt(dc) == 1 {
			return helper.NewErrorResponse(errors.New("retry"))
		}
		return helper.NewSuccessResponse()
	})
	p := buildConfig(t, parseConfig(t, `pipeline: [{task: read, name: RunDespiteObserver, config: {retry: {max_retries: 1}}}]`))
	var delivered []starriver.EventKind
	dc := NewDataContext(context.Background(), p, nil, SetObserver(func(e starriver.Event) {
		delivered = append(delivered, e.Kind)
		panic("recorder failed")
	}))
	result := p.Run(dc)
	require.NoError(t, result.Error)
	assert.Equal(t, starriver.PipelineStatusSuccess, result.Status)
	assert.Contains(t, delivered, starriver.EventRetryScheduled)
	assert.Contains(t, delivered, starriver.EventPipelineFinished)
}

func TestObserver_CanceledRetryDoesNotStartAnotherAttempt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	registerTask("CancelObserved", func(starriver.DataContext) starriver.Response {
		return helper.NewErrorResponse(errors.New("try later"))
	})
	pc := parseConfig(t, `
pipeline:
  - task: send
    name: CancelObserved
    config: {retry: {max_retries: 2, initial_delay: 1h}}
  - {task: fallback, name: "@not", depends: [{task: send}]}
`)
	p := buildConfig(t, pc)
	var events []starriver.Event
	dc := NewDataContext(ctx, p, nil, SetObserver(func(e starriver.Event) {
		events = append(events, e)
		if e.Kind == starriver.EventRetryScheduled {
			cancel()
		}
	}))
	r := p.Run(dc)
	require.ErrorIs(t, r.Error, context.Canceled)
	require.Equal(t, []starriver.EventKind{
		starriver.EventPipelineStarted, starriver.EventTaskStarted, starriver.EventAttemptStarted,
		starriver.EventAttemptFinished, starriver.EventRetryScheduled,
		starriver.EventTaskFinished, starriver.EventPipelineFinished,
	}, eventKinds(events))
	assert.Equal(t, 1, events[5].Attempt)
	assert.Equal(t, context.Canceled.Error(), events[5].Error)
	assert.Equal(t, starriver.PipelineStatusFailure, events[6].PipelineStatus)
	assert.Contains(t, events[6].Error, context.Canceled.Error())
}

func TestObserver_SerialDeliveryWithinRun(t *testing.T) {
	pc := parseConfig(t, `
concurrency: 3
pipeline:
  - {task: root, name: "@any"}
  - {task: left, name: "@any", depends: [{task: root}]}
  - {task: right, name: "@any", depends: [{task: root}]}
  - {task: middle, name: "@any", depends: [{task: root}]}
`)
	p := buildConfig(t, pc)
	var active, total atomic.Int32
	var concurrent atomic.Bool
	var order []string
	dc := NewDataContext(context.Background(), p, nil, SetObserver(func(e starriver.Event) {
		total.Add(1)
		if active.Add(1) > 1 {
			concurrent.Store(true)
		}
		if e.Kind == starriver.EventAttemptStarted {
			time.Sleep(time.Millisecond)
		}
		if e.Kind == starriver.EventTaskStarted {
			order = append(order, e.TaskID)
		}
		active.Add(-1)
	}))
	r := p.Run(dc)
	require.NoError(t, r.Error)
	assert.False(t, concurrent.Load())
	assert.EqualValues(t, 18, total.Load())
	assert.ElementsMatch(t, []string{"root", "left", "middle", "right"}, order)
}

func TestObserver_RoutingDecisions(t *testing.T) {
	registerTask("ObservedReject", func(starriver.DataContext) starriver.Response {
		return helper.NewErrorResponse(errors.New("rejected"))
	})
	pc := parseConfig(t, `
pipeline:
  - task: work
    name: ObservedReject
    config: {retry: {max_retries: 1}, always_pass: true}
  - {task: fallback, name: "@not", depends: [{task: work}]}
  - {task: skip, name: ObservedReject, config: {skip_execution: true}, depends: [{task: work}]}
`)
	p := buildConfig(t, pc)
	var attempts []starriver.Event
	finished := map[string]starriver.Event{}
	dc := NewDataContext(context.Background(), p, nil, SetObserver(func(e starriver.Event) {
		switch e.Kind {
		case starriver.EventAttemptFinished:
			attempts = append(attempts, e)
		case starriver.EventTaskFinished:
			finished[e.TaskID] = e
		}
	}))
	result := p.Run(dc)
	require.NoError(t, result.Error)
	require.Len(t, attempts, 2)
	assert.False(t, attempts[1].Pass)
	require.Len(t, finished, 3)
	for id, status := range result.State {
		assert.Equal(t, status, finished[id].TaskStatus)
	}
	assert.True(t, finished["work"].Pass)
	assert.Equal(t, 2, finished["work"].Attempt)
	assert.True(t, finished["skip"].Pass)
	assert.Zero(t, finished["skip"].Attempt)
	assert.False(t, finished["fallback"].Pass)
	assert.Zero(t, finished["fallback"].Attempt)
}

func TestObserver_TimedOutAttempt(t *testing.T) {
	registerTask("ObserveTimeout", func(dc starriver.DataContext) starriver.Response {
		if starriver.Attempt(dc) == 1 {
			<-dc.Done()
			return helper.NewSuccessResponse()
		}
		return helper.NewSuccessResponse()
	})
	p := buildConfig(t, parseConfig(t, `
timeout: 2s
pipeline:
  - task: call
    name: ObserveTimeout
    config: {retry: {attempt_timeout: 60ms, max_retries: 1}}
`))
	var attempts []starriver.Event
	var final starriver.Event
	r := p.Run(NewDataContext(context.Background(), p, nil, SetObserver(func(e starriver.Event) {
		switch e.Kind {
		case starriver.EventAttemptFinished:
			attempts = append(attempts, e)
		case starriver.EventTaskFinished:
			final = e
		}
	})))
	require.NoError(t, r.Error)
	require.Len(t, attempts, 2)
	assert.Equal(t, context.DeadlineExceeded.Error(), attempts[0].Error)
	assert.Equal(t, starriver.TaskStatusFailure, attempts[0].TaskStatus)
	assert.Equal(t, starriver.TaskStatusSuccess, attempts[1].TaskStatus)
	assert.True(t, final.Pass)
	assert.Equal(t, 2, final.Attempt)
	assert.GreaterOrEqual(t, final.Duration, attempts[0].Duration+attempts[1].Duration)
}

func TestObserver_TaskDurationIncludesConditionReads(t *testing.T) {
	p := buildConfig(t, parseConfig(t, `
timeout: 1s
pipeline:
  - {task: root, name: "@any"}
  - task: send
    name: "@any"
    config: {timeout: 20ms}
    depends: [{task: root, condition: {key: approved, operator: "==", value: true}}]
`))
	var start, end starriver.Event
	dc := NewDataContext(context.Background(), p, nil, SetSharedDataStore(waitingStore{NewSharedDataStore()}),
		SetObserver(func(e starriver.Event) {
			if e.TaskID == "send" {
				switch e.Kind {
				case starriver.EventTaskStarted:
					start = e
				case starriver.EventTaskFinished:
					end = e
				}
			}
		}))
	r := p.Run(dc)
	require.ErrorIs(t, r.Error, context.DeadlineExceeded)
	assert.Zero(t, end.Attempt)
	assert.Equal(t, starriver.TaskStatusFailure, end.TaskStatus)
	assert.Contains(t, end.Error, context.DeadlineExceeded.Error())
	assert.GreaterOrEqual(t, end.Duration, 20*time.Millisecond)
	assert.Equal(t, end.Time.Sub(start.Time), end.Duration)
}

func TestObserver_StartsBeforeConditionCompletes(t *testing.T) {
	store := &delayedConditionStore{NewSharedDataStore(), make(chan struct{}), make(chan struct{})}
	p := buildConfig(t, parseConfig(t, `
pipeline:
  - {task: start, name: "@any"}
  - task: gated
    name: "@any"
    depends: [{task: start, condition: {key: gate, operator: "==", value: true}}]
`))
	started := make(chan struct{}, 1)
	dc := NewDataContext(context.Background(), p, nil, SetSharedDataStore(store), SetObserver(func(e starriver.Event) {
		if e.Kind == starriver.EventTaskStarted && e.TaskID == "gated" {
			started <- struct{}{}
		}
	}))
	done := make(chan starriver.Result, 1)
	go func() { done <- p.Run(dc) }()
	select {
	case <-store.entered:
		select {
		case <-started:
		default:
			t.Error("cannot identify the task waiting in its condition")
		}
	case <-time.After(time.Second):
		t.Error("condition was not evaluated")
	}
	close(store.release)
	select {
	case r := <-done:
		require.NoError(t, r.Error)
	case <-time.After(time.Second):
		t.Fatal("pipeline did not finish")
	}
}
