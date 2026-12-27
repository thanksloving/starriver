package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

func TestObserver_EngineAndLegacyHandlers(t *testing.T) {
	var engineEvents, local []starriver.Event
	var ended []string
	legacy := &eventRecorder{end: func(dc starriver.DataContext) { ended = append(ended, dc.Pipeline().GetName()) }}
	engine := NewRiverEngine(SetEventHandler(legacy), SetEngineObserver(func(e starriver.Event) {
		engineEvents = append(engineEvents, e)
	}))
	defer engine.Destroy()
	conf := parseConfig(t, `
name: sync
pipeline:
  - task: sub
    name: SubPipeline
    config:
      params:
        - {name: PipelineConf, type: literal, literal: {name: child, pipeline: [{task: root, name: "@any"}]}}
`)
	p := buildConfig(t, conf)
	ctx := context.Background()
	first := engine.Run(NewDataContext(ctx, p, nil, SetChildEventHandler(legacy)), p)
	require.NoError(t, first.Error)
	require.Len(t, engineEvents, 12)
	assert.Equal(t, []string{"child", "sync"}, ended)

	p = buildConfig(t, conf)
	dc := NewDataContext(ctx, p, nil, SetObserver(func(e starriver.Event) { local = append(local, e) }))
	second := engine.Run(dc, p)
	require.NoError(t, second.Error)
	assert.Len(t, engineEvents, 12, "a run-specific observer takes precedence")
	assert.Len(t, local, 12)
	assert.Equal(t, []string{"child", "sync", "sync"}, ended)
}

func TestObserver_ScheduledRun(t *testing.T) {
	finished := make(chan starriver.Event, 1)
	engine := NewRiverEngine(SetEngineObserver(func(e starriver.Event) {
		if e.Kind == starriver.EventPipelineFinished {
			select {
			case finished <- e:
			default:
			}
		}
	}))
	defer engine.Destroy()
	conf := parseConfig(t, `name: scheduled
pipeline: [{task: root, name: "@any"}]`)
	require.NoError(t, engine.Schedule("* * * * * *", conf, nil))
	select {
	case event := <-finished:
		assert.Equal(t, "scheduled", event.Pipeline)
		assert.Equal(t, starriver.PipelineStatusSuccess, event.PipelineStatus)
		assert.NotEmpty(t, event.TraceID)
	case <-time.After(4 * time.Second):
		t.Fatal("scheduled run did not report its outcome")
	}
}

func TestObserver_EngineCancellationBeforeAdmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var events []starriver.Event
	engine := NewRiverEngine(func(engine *RiverEngine) { engine.WorkerConcurrency = 1 }, SetEngineObserver(func(e starriver.Event) {
		events = append(events, e)
		if e.Kind == starriver.EventPipelineStarted {
			cancel()
		}
	}))
	defer engine.Destroy()
	engine.Semaphore.Acquire()
	defer engine.Semaphore.Release()
	p := buildConfig(t, parseConfig(t, `pipeline: [{task: root, name: "@any"}]`))
	r := engine.Run(NewDataContext(ctx, p, nil), p)
	require.ErrorIs(t, r.Error, context.Canceled)
	require.Equal(t, []starriver.EventKind{starriver.EventPipelineStarted, starriver.EventPipelineFinished}, eventKinds(events))
	assert.Equal(t, starriver.PipelineStatusFailure, events[1].PipelineStatus)
	assert.Equal(t, context.Canceled.Error(), events[1].Error)
}

func TestObserver_OptOut(t *testing.T) {
	var seen []starriver.Event
	engine := NewRiverEngine(SetEngineObserver(func(e starriver.Event) { seen = append(seen, e) }))
	defer engine.Destroy()
	for _, direct := range []bool{true, false} {
		p := buildConfig(t, parseConfig(t, `pipeline: [{task: start, name: "@any"}]`))
		dc := NewDataContext(context.Background(), p, nil, SetObserver(nil))
		if direct {
			require.NoError(t, p.Run(dc).Error)
		} else {
			require.NoError(t, engine.Run(dc, p).Error)
		}
		_, traced := TraceFromContext(dc.Context())
		assert.False(t, traced)
		assert.Empty(t, seen)
	}
}

type observedWrapper struct{ starriver.Pipeline }

func TestObserver_WrappedPipelineKeepsRootTrace(t *testing.T) {
	registerTask("WrappedHold", func(dc starriver.DataContext) starriver.Response {
		if dc.Pipeline().GetTaskStatus("hold") == starriver.TaskStatusInit {
			return helper.NewBlockedResponse()
		}
		return helper.NewSuccessResponse()
	})
	conf := parseConfig(t, `name: job
pipeline: [{task: hold, name: WrappedHold}]`)
	var events []starriver.Event
	engine := NewRiverEngine(SetEngineObserver(func(e starriver.Event) { events = append(events, e) }))
	defer engine.Destroy()
	p := buildConfig(t, conf)
	ctx := context.Background()
	first := engine.Run(NewDataContext(ctx, p, nil, SetRequestID("first")), observedWrapper{p})
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status)
	store := NewSharedDataStore()
	require.NoError(t, store.Unmarshal(first.Snapshot))
	dc, restored, err := Rebuild(ctx, conf, first.State, store, nil, SetRequestID("second"))
	require.NoError(t, err)
	result := engine.Run(dc, observedWrapper{restored})
	require.NoError(t, result.Error)
	var roots []starriver.Event
	for _, event := range events {
		if event.Kind == starriver.EventPipelineStarted {
			roots = append(roots, event)
		}
	}
	require.Equal(t, 2, len(roots))
	assert.Equal(t, "first", roots[1].TraceID)
	assert.Equal(t, "job#second", roots[1].RequestID)
	assert.Equal(t, "WrappedHold", events[1].Component)
}
