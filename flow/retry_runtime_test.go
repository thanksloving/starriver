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

func TestRetry_TaskDeadlineIncludesBackoff(t *testing.T) {
	var calls atomic.Int32
	registerTask("SlowRetry", func(starriver.DataContext) starriver.Response {
		calls.Add(1)
		return helper.NewErrorResponse(errors.New("not ready"))
	})
	r := runYAML(t, `
timeout: 2s
pipeline:
  - task: call
    name: SlowRetry
    config:
      timeout: 50ms
      retry: {max_retries: 2, initial_delay: 1h}
`, nil)
	require.ErrorIs(t, r.Error, context.DeadlineExceeded)
	assert.Equal(t, starriver.TaskStatusFailure, r.State["call"])
	assert.EqualValues(t, 1, calls.Load())
}

func TestRetry_AttemptTimeout(t *testing.T) {
	var calls atomic.Int32
	registerTask("TimeoutOnce", func(dc starriver.DataContext) starriver.Response {
		if calls.Add(1) == 1 {
			<-dc.Done()
			return helper.NewSuccessDataResponse(map[string]any{"value": "late"})
		}
		return helper.NewSuccessDataResponse(map[string]any{"value": "on time"})
	})
	conf, err := LoadPipelineByJsonStrict(`{"result":["value"],"pipeline":[{"task":"call","name":"TimeoutOnce","config":{"timeout":"600ms","retry":{"max_retries":1,"attempt_timeout":"40ms","only_transient":true}}}]}`)
	require.NoError(t, err)
	result := runWorkflow(t, *conf)
	require.NoError(t, result.Error)
	assert.Equal(t, "on time", result.Data["value"])
	assert.EqualValues(t, 2, calls.Load())
}

func TestRetry_DoesNotOverlapTimedOutWorker(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	exited := make(chan struct{})
	registerTask("Uncooperative", func(dc starriver.DataContext) starriver.Response {
		if calls.Add(1) == 1 {
			defer close(exited)
			<-release
			dc.Set("late", true)
		}
		return helper.NewSuccessResponse()
	})
	p := buildConfig(t, parseConfig(t, `
concurrency: 3
timeout: 1s
pipeline:
  - task: action
    name: Uncooperative
    config: {retry: {max_retries: 1, attempt_timeout: 40ms}}
`))
	store := NewSharedDataStore()
	ctx := context.Background()
	result := p.Run(NewDataContext(ctx, p, nil, SetSharedDataStore(store)))
	close(release)
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("worker did not exit")
	}
	assert.ErrorIs(t, result.Error, context.DeadlineExceeded)
	assert.EqualValues(t, 1, calls.Load())
	_, written := store.Get(ctx, "late")
	assert.False(t, written)
}

func TestRetry_CanceledDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempt := make(chan context.Context, 1)
	var calls atomic.Int32
	registerTask("WaitForRetry", func(dc starriver.DataContext) starriver.Response {
		calls.Add(1)
		attempt <- dc.Context()
		return helper.NewErrorResponse(errors.New("busy"))
	})
	p := buildConfig(t, parseConfig(t, `
pipeline:
  - task: fetch
    name: WaitForRetry
    config: {retry: {max_retries: 1, initial_delay: 1h}}
  - {task: fallback, name: "@not", depends: [{task: fetch}]}
`))
	result := make(chan starriver.Result, 1)
	go func() { result <- p.Run(NewDataContext(ctx, p, nil)) }()
	select {
	case dc := <-attempt:
		select {
		case <-dc.Done():
		case <-time.After(time.Second):
			t.Fatal("failed attempt was not canceled")
		}
	case <-time.After(time.Second):
		t.Fatal("task did not run")
	}
	cancel()
	select {
	case r := <-result:
		require.ErrorIs(t, r.Error, context.Canceled)
		assert.EqualValues(t, 1, calls.Load())
		assert.Equal(t, starriver.TaskStatusInit, r.State["fallback"])
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt backoff")
	}
}

func TestRetry_QueuedDeadlineAbortsBusySibling(t *testing.T) {
	var first atomic.Bool
	stopped := make(chan error, 2)
	registerTask("Contended", func(dc starriver.DataContext) starriver.Response {
		if !first.Swap(true) {
			// Leave a gap between the two task deadlines, regardless of branch order.
			time.Sleep(40 * time.Millisecond)
			return helper.NewErrorResponse(errors.New("retry later"))
		}
		<-dc.Done()
		stopped <- dc.Err()
		return helper.NewErrorResponse(dc.Err())
	})
	r := runYAML(t, `
concurrency: 1
timeout: 2s
pipeline:
  - {task: start, name: "@any"}
  - task: left
    name: Contended
    depends: [{task: start}]
    config: &limited {timeout: 150ms, abort_if_error: true, retry: {max_retries: 1, initial_delay: 5ms}}
  - {task: right, name: Contended, depends: [{task: start}], config: *limited}
`, nil)
	require.ErrorIs(t, r.Error, context.DeadlineExceeded)
	select {
	case err := <-stopped:
		assert.ErrorIs(t, err, context.Canceled, "the queued retry must abort its sibling at its own deadline")
	case <-time.After(time.Second):
		t.Fatal("sibling still running")
	}
}

// Hold the scheduler in the second condition while the first task finishes.
type waitingForCompletion struct {
	starriver.SharedDataStore
	started chan context.Context
	reads   int
}

func (s *waitingForCompletion) Get(ctx context.Context, key string) (any, bool) {
	if key != "gate" {
		return s.SharedDataStore.Get(ctx, key)
	}
	s.reads++
	if s.reads == 1 {
		return true, true
	}
	select {
	case task := <-s.started:
		select {
		case <-task.Done():
			return true, true
		case <-time.After(150 * time.Millisecond):
			return false, true
		}
	case <-ctx.Done():
		return false, false
	}
}

func TestRetry_NormalTaskReleasesContextOnReturn(t *testing.T) {
	store := &waitingForCompletion{SharedDataStore: NewSharedDataStore(), started: make(chan context.Context, 2)}
	registerTask("RecordContext", func(dc starriver.DataContext) starriver.Response {
		store.started <- dc.Context()
		return helper.NewSuccessResponse()
	})
	p := buildConfig(t, parseConfig(t, `
timeout: 2s
concurrency: 2
pipeline:
  - {task: start, name: "@any"}
  - task: x
    name: RecordContext
    depends: &gate [{task: start, condition: {key: gate, operator: "==", value: true}}]
  - {task: y, name: RecordContext, depends: *gate}
`))
	r := p.Run(NewDataContext(context.Background(), p, nil, SetSharedDataStore(store)))
	require.NoError(t, r.Error)
	assert.Equal(t, starriver.TaskStatusSuccess, r.State["x"])
	assert.Equal(t, starriver.TaskStatusSuccess, r.State["y"])
}

func TestRetry_ComponentDeadline(t *testing.T) {
	for _, tc := range []struct{ name, config string }{
		{"attempt timeout", "{retry: {max_retries: 1, attempt_timeout: 200ms, only_transient: true}}"},
		{"task timeout", "{timeout: 1s, retry: {max_retries: 1, only_transient: true}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			registerTask("CustomDeadline", func(dc starriver.DataContext) starriver.Response {
				if calls.Add(1) == 1 {
					cancel := dc.WithTimeout(15 * time.Millisecond)
					defer cancel()
					<-dc.Done()
					return helper.NewErrorResponse(dc.Err())
				}
				return helper.NewSuccessResponse()
			})
			r := runYAML(t, "pipeline: [{task: call, name: CustomDeadline, config: "+tc.config+"}]", nil)
			require.NoError(t, r.Error)
			assert.EqualValues(t, 2, calls.Load())
		})
	}
}

func TestRetry_BackoffAndAttemptIsolation(t *testing.T) {
	type key struct{}
	var trace []int
	var starts []time.Time
	registerTask("RetryIsolated", func(dc starriver.DataContext) starriver.Response {
		trace = append(trace, starriver.Attempt(dc))
		starts = append(starts, time.Now())
		input, _ := dc.Get("input")
		if dc.Value(key{}) != nil || input.(map[string]any)["name"] != "original" {
			return helper.NewErrorResponse(starriver.Permanent(errors.New("attempt state leaked")))
		}
		if len(trace) == 1 {
			input.(map[string]any)["name"] = "changed"
			dc.WithValue(key{}, true)
			return helper.NewErrorResponse(errors.New("busy"))
		}
		return helper.NewSuccessResponse()
	})
	r := runYAML(t, `
pipeline:
  - {task: source, name: "@any"}
  - task: process
    name: RetryIsolated
    depends: [{task: source, properties: {input: {name: original}}}]
    config: {retry: {max_retries: 1, initial_delay: 15ms}}
`, nil)
	require.NoError(t, r.Error)
	require.Equal(t, []int{1, 2}, trace)
	assert.GreaterOrEqual(t, starts[1].Sub(starts[0]), 15*time.Millisecond)
}

func TestRetry_CapacityTimeoutPreservesRemainingAttempts(t *testing.T) {
	var active, calls atomic.Int32
	registerTask("SlowCleanup", func(dc starriver.DataContext) starriver.Response {
		running := active.Add(1)
		defer active.Add(-1)
		if running != 1 {
			return helper.NewErrorResponse(starriver.Permanent(errors.New("attempts overlapped")))
		}
		if calls.Add(1) == 1 {
			<-dc.Done()
			// Cleanup takes longer than the next attempt's wait for capacity.
			time.Sleep(110 * time.Millisecond)
			return helper.NewErrorResponse(dc.Err())
		}
		return helper.NewSuccessResponse()
	})
	r := runYAML(t, `
timeout: 2s
pipeline:
  - task: send
    name: SlowCleanup
    config: {retry: {max_retries: 4, attempt_timeout: 80ms, only_transient: true}}
`, nil)
	require.NoError(t, r.Error)
	assert.EqualValues(t, 2, calls.Load())
}
