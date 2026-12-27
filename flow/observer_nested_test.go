package flow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

func TestObserver_NestedLoopTrace(t *testing.T) {
	pc := parseConfig(t, `
name: root
pipeline:
  - task: items
    name: Loop
    config:
      params:
        - {name: Items, type: literal, literal: [a, b]}
        - name: PipelineConf
          type: literal
          literal:
            name: each
            pipeline:
              - task: sub
                name: SubPipeline
                config:
                  params:
                    - name: PipelineConf
                      type: literal
                      literal:
                        name: nested
                        pipeline: [{task: leaf, name: "@any"}]
`)
	p := buildConfig(t, pc)
	var events []starriver.Event
	dc := NewDataContext(context.Background(), p, nil, SetRequestID("items-1"), SetObserver(func(e starriver.Event) {
		events = append(events, e)
	}))
	result := p.Run(dc)
	require.NoError(t, result.Error)
	started := make(map[string]starriver.Event)
	var items, nested []string
	for _, e := range events {
		require.Equal(t, "items-1", e.TraceID)
		switch e.Kind {
		case starriver.EventPipelineStarted, starriver.EventTaskStarted, starriver.EventAttemptStarted:
			require.NotContains(t, started, e.SpanID)
			if len(started) == 0 {
				assert.Empty(t, e.ParentSpanID)
			} else {
				require.Contains(t, started, e.ParentSpanID)
			}
			started[e.SpanID] = e
			if e.Kind == starriver.EventPipelineStarted && e.Pipeline != "root" {
				parent := started[e.ParentSpanID]
				require.Equal(t, starriver.EventAttemptStarted, parent.Kind)
				if e.Pipeline == "each" {
					assert.Equal(t, "items", parent.TaskID)
					items = append(items, e.RequestID)
				} else {
					assert.Equal(t, "sub", parent.TaskID)
					nested = append(nested, e.SpanID)
				}
			}
		default:
			require.Contains(t, started, e.SpanID)
			delete(started, e.SpanID)
		}
	}
	assert.Empty(t, started)
	assert.Equal(t, []string{"each#root#items-1-loop-0", "each#root#items-1-loop-1"}, items)
	require.Len(t, nested, 2)
	assert.NotEqual(t, nested[0], nested[1])
}

func TestObserver_ResumeKeepsTraceAndRemainingAttempt(t *testing.T) {
	registerTask("ObservedPause", func(dc starriver.DataContext) starriver.Response {
		if starriver.Attempt(dc) == 1 {
			return helper.NewErrorResponse(errors.New("retry"))
		}
		if dc.Pipeline().GetTaskStatus("pause") == starriver.TaskStatusInit {
			return helper.NewBlockedResponse()
		}
		return helper.NewSuccessResponse()
	})
	pc := parseConfig(t, `
name: batch
pipeline:
  - {task: done, name: "@any"}
  - task: pause
    name: ObservedPause
    depends: [{task: done}]
    config: {retry: {max_retries: 1}}
  - {task: next, name: "@any", depends: [{task: pause}]}
`)
	var events []starriver.Event
	record := SetObserver(func(e starriver.Event) { events = append(events, e) })
	p := buildConfig(t, pc)
	first := p.Run(NewDataContext(context.Background(), p, nil, record))
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status)
	require.NotEmpty(t, events)
	root := events[0]
	assert.Equal(t, starriver.PipelineStatusInit, root.PipelineStatus)
	assert.Equal(t, starriver.PipelineStatusBlocked, events[len(events)-1].PipelineStatus)
	for _, e := range events {
		assert.NotEqual(t, "next", e.TaskID)
	}
	events = nil
	store := NewSharedDataStore()
	require.NoError(t, store.Unmarshal(first.Snapshot))
	dc, resumed, err := Rebuild(context.Background(), pc, first.State, store, nil, record)
	require.NoError(t, err)
	last := resumed.Run(dc)
	require.NoError(t, last.Error)
	require.NotEmpty(t, events)
	assert.Equal(t, starriver.PipelineStatusBlocked, events[0].PipelineStatus)
	assert.NotEqual(t, root.SpanID, events[0].SpanID)
	var attempts []int
	for _, e := range events {
		require.Equal(t, root.TraceID, e.TraceID)
		assert.NotEqual(t, "done", e.TaskID)
		if e.Kind == starriver.EventTaskStarted && e.TaskID == "pause" {
			assert.Equal(t, starriver.TaskStatusBlocked, e.TaskStatus)
		}
		if e.Kind == starriver.EventAttemptStarted {
			attempts = append(attempts, e.Attempt)
		}
	}
	assert.Equal(t, []int{2, 1}, attempts)
}

// Delay the child scheduler in a user store, past its parent's cancellation.
type delayedConditionStore struct {
	starriver.SharedDataStore
	entered, release chan struct{}
}

func (s *delayedConditionStore) NewChildStore() starriver.SharedDataStore {
	return &delayedConditionStore{NewSharedDataStore(), s.entered, s.release}
}

func (s *delayedConditionStore) Get(ctx context.Context, key string) (any, bool) {
	if key == "gate" {
		close(s.entered)
		<-s.release
		return true, true
	}
	return s.SharedDataStore.Get(ctx, key)
}

func TestObserver_ParentCancellationClosesNestedEvents(t *testing.T) {
	p := buildConfig(t, parseConfig(t, `
name: parent
pipeline:
  - task: sub
    name: SubPipeline
    config:
      params:
        - name: PipelineConf
          type: literal
          literal:
            name: child
            pipeline:
              - {task: root, name: "@any"}
              - task: gated
                name: "@any"
                depends: [{task: root, condition: {key: gate, operator: "==", value: true}}]
`))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := &delayedConditionStore{NewSharedDataStore(), make(chan struct{}), make(chan struct{})}
	done := make(chan struct{})
	ended := &eventRecorder{end: func(starriver.DataContext) { close(done) }}
	var events []starriver.Event
	dc := NewDataContext(ctx, p, nil, SetSharedDataStore(store), SetChildEventHandler(ended),
		SetObserver(func(e starriver.Event) { events = append(events, e) }))
	results := make(chan starriver.Result, 1)
	go func() { results <- p.Run(dc) }()
	select {
	case <-store.entered:
	case <-time.After(time.Second):
		close(store.release)
		t.Fatal("child did not reach its condition")
	}
	cancel()
	select {
	case r := <-results:
		require.ErrorIs(t, r.Error, context.Canceled)
	case <-time.After(time.Second):
		close(store.release)
		t.Fatal("parent kept waiting for the child store")
	}
	atReturn := len(events)
	close(store.release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("child did not finish")
	}
	require.Len(t, events, atReturn, "received events after the parent returned")
	require.NotEmpty(t, events)
	var endedChild bool
	for _, e := range events {
		if e.Kind == starriver.EventPipelineFinished && e.Pipeline == "child" {
			endedChild = true
			assert.Equal(t, starriver.PipelineStatusFailure, e.PipelineStatus)
			assert.Contains(t, e.Error, context.Canceled.Error())
		}
	}
	assert.True(t, endedChild)
	assert.Equal(t, "parent", events[len(events)-1].Pipeline)
	assert.Equal(t, starriver.EventPipelineFinished, events[len(events)-1].Kind)
}

func TestObserver_ExplicitChildObserverOverridesParent(t *testing.T) {
	child := parseConfig(t, `name: private
pipeline: [{task: other, name: "@any"}]`)
	parent := parseConfig(t, `name: public
pipeline: [{task: invoke, name: InvokeObservedChild}]`)
	var outer, own []starriver.Event
	var disabledHasTrace bool
	registerTask("InvokeObservedChild", func(dc starriver.DataContext) starriver.Response {
		for _, handler := range []starriver.Observer{nil, func(e starriver.Event) { own = append(own, e) }} {
			p, err := NewPipeline(child)
			if err != nil {
				return helper.NewFatalResponse(err)
			}
			sub := NewDataContext(dc.Context(), p, nil, SetObserver(handler))
			if r := p.Run(sub); r.Error != nil {
				return helper.NewFatalResponse(r.Error)
			}
			if handler == nil {
				_, disabledHasTrace = TraceFromContext(sub.Context())
			}
		}
		return helper.NewSuccessResponse()
	})
	p := buildConfig(t, parent)
	r := p.Run(NewDataContext(context.Background(), p, nil, SetObserver(func(e starriver.Event) { outer = append(outer, e) })))
	require.NoError(t, r.Error)
	assert.False(t, disabledHasTrace)
	assert.Equal(t, 6, len(outer))
	require.Len(t, own, 6)
	assert.Empty(t, own[0].ParentSpanID)
	for _, e := range own {
		assert.Equal(t, "private", e.Pipeline)
	}
}

func TestObserver_ReentrantWorkflow(t *testing.T) {
	outer := buildConfig(t, parseConfig(t, `name: outer
pipeline: [{task: top, name: "@any"}]`))
	inner := buildConfig(t, parseConfig(t, `name: inner
pipeline: [{task: nested, name: "@any"}]`))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var dc starriver.DataContext
	var events []starriver.Event
	var nested starriver.Result
	dc = NewDataContext(ctx, outer, nil, SetObserver(func(e starriver.Event) {
		events = append(events, e)
		if e.Pipeline == "outer" && e.Kind == starriver.EventTaskStarted {
			nested = inner.Run(NewDataContext(dc.Context(), inner, nil))
		}
	}))
	done := make(chan starriver.Result, 1)
	go func() { done <- outer.Run(dc) }()
	select {
	case result := <-done:
		require.NoError(t, result.Error)
		require.Equal(t, starriver.PipelineStatusSuccess, nested.Status)
		require.Len(t, events, 12)
		assert.Equal(t, "outer", events[len(events)-1].Pipeline)
		assert.Equal(t, starriver.EventPipelineFinished, events[len(events)-1].Kind)
	case <-ctx.Done():
		t.Fatal("recorder deadlocked when running a workflow with the same parent context")
	}
}
