package flow

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

type partialLookup struct{ starriver.Response }

func (partialLookup) GetData() map[string]any { return map[string]any{"record": "partial"} }

func TestRetry_PublishesOnlyFinalResult(t *testing.T) {
	calls := 0
	registerTask("TransientLookup", func(dc starriver.DataContext) starriver.Response {
		calls++
		if _, seen := dc.GetDependNodeValue("lookup", "record"); seen {
			return helper.NewFatalResponse(errors.New("partial result was published"))
		}
		if calls < 3 {
			return partialLookup{helper.NewErrorResponse(errors.New("unavailable"))}
		}
		return helper.NewSuccessDataResponse(map[string]any{"record": "ready"})
	})
	r := runYAML(t, `
pipeline:
  - task: lookup
    name: TransientLookup
    config: {retry: {max_retries: 2}, abort_if_error: true}
  - {task: fallback, name: "@not", depends: [{task: lookup}]}
  - {task: use, name: "@any", depends: [{task: lookup, condition: {key: record, operator: "==", value: ready}}]}
`, nil)
	require.NoError(t, r.Error)
	assert.Equal(t, 3, calls)
	assert.Equal(t, starriver.TaskStatusSuccess, r.State["lookup"])
	assert.Equal(t, starriver.TaskStatusSkipped, r.State["fallback"])
	assert.Equal(t, starriver.TaskStatusSuccess, r.State["use"])
}

func TestRetry_StrictLimits(t *testing.T) {
	const raw = `pipeline:
  - task: action
    name: TestNode
    config:
      retry: {max_retries: -1}
`
	conf, err := LoadPipelineByYamlStrict(raw)
	require.NoError(t, err)
	_, err = NewPipeline(*conf)
	require.ErrorContains(t, err, "max_retries")
	assert.ErrorContains(t, err, "action")
	_, err = LoadPipelineByJsonStrict(`{"pipeline":[{"task":"x","name":"TestNode","config":{"retry":{"max_retriess":2}}}]}`)
	assert.ErrorContains(t, err, "max_retriess")
}

type rejectedInput struct{ error }

func (rejectedInput) Retryable() bool { return false }

func TestRetry_ClassifiesErrorsBeforeRouting(t *testing.T) {
	bad := errors.New("input rejected")
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"ordinary", bad, 3},
		{"permanent", rejectedInput{bad}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			registerTask("LookupError", func(starriver.DataContext) starriver.Response {
				calls++
				return helper.NewErrorResponse(tc.err)
			})
			r := runYAML(t, `
pipeline:
  - {task: read, name: LookupError, config: {retry: {max_retries: 2}}}
`, nil)
			require.ErrorIs(t, r.Error, tc.err)
			assert.Equal(t, tc.want, calls)
		})
	}
}

func TestRetry_TransientOnly(t *testing.T) {
	cause := errors.New("upstream unavailable")
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"marked", fmt.Errorf("read: %w", starriver.Transient(cause)), 2},
		{"ordinary", cause, 1},
		{"deadline", context.DeadlineExceeded, 2},
		{"explicitly permanent", starriver.Permanent(context.DeadlineExceeded), 1},
		{"canceled", starriver.Transient(context.Canceled), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			registerTask("LookupTransient", func(starriver.DataContext) starriver.Response {
				calls++
				return helper.NewErrorResponse(tc.err)
			})
			conf, err := LoadPipelineByYamlStrict(`pipeline: [{task: fetch, name: LookupTransient, config: {retry: {max_retries: 1, only_transient: true}}}]`)
			require.NoError(t, err)
			r := runWorkflow(t, *conf)
			assert.Equal(t, tc.want, calls)
			assert.ErrorIs(t, r.Error, tc.err)
			if tc.name == "marked" {
				assert.ErrorIs(t, r.Error, cause)
			}
		})
	}
}

func TestRetry_StopsAtNonRetryableResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reply  func() starriver.Response
		status starriver.TaskStatus
	}{
		{"blocked", helper.NewBlockedResponse, starriver.TaskStatusBlocked},
		{"skipped", func() starriver.Response { return skippedResponse{helper.NewSuccessResponse()} }, starriver.TaskStatusSkipped},
		{"warning", func() starriver.Response { return helper.NewWarnResponse(errors.New("warning")) }, starriver.TaskStatusSuccess},
		{"fatal", func() starriver.Response { return helper.NewFatalResponse(errors.New("fatal")) }, starriver.TaskStatusFailure},
		{"nil", func() starriver.Response { return nil }, starriver.TaskStatusFailure},
		{"panic", func() starriver.Response { panic("broken") }, starriver.TaskStatusFailure},
		{"checkpoint", func() starriver.Response { return helper.NewErrorResponse(starriver.Transient(ErrCheckpoint)) }, starriver.TaskStatusFailure},
		{"setup", func() starriver.Response { return helper.NewErrorResponse(ErrChildSetup) }, starriver.TaskStatusFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			registerTask("NoRetry", func(starriver.DataContext) starriver.Response {
				calls++
				return tc.reply()
			})
			r := runYAML(t, `pipeline: [{task: fetch, name: NoRetry, config: {retry: {max_retries: 2}}}]`, nil)
			assert.Equal(t, 1, calls)
			assert.Equal(t, tc.status, r.State["fetch"])
		})
	}
}

type lateInputStore struct {
	starriver.SharedDataStore
	missing bool
}

func (s *lateInputStore) Get(ctx context.Context, k string) (any, bool) {
	if k == "input" {
		if s.missing {
			s.missing = false
			return nil, false
		}
		return true, true
	}
	return s.SharedDataStore.Get(ctx, k)
}

func TestRetry_BindingErrorIsTerminal(t *testing.T) {
	p := buildConfig(t, parseConfig(t, `
pipeline:
  - task: process
    name: TestNode
    config:
      retry: {max_retries: 2}
      params: [{name: Pass, type: variable, variable: input, required: true}]
`))
	store := &lateInputStore{NewSharedDataStore(), true}
	result := p.Run(NewDataContext(context.Background(), p, nil, SetSharedDataStore(store)))
	assert.ErrorContains(t, result.Error, "input")
}

func TestRetry_BackoffConfiguration(t *testing.T) {
	y, err := LoadPipelineByYamlStrict(`
pipeline:
  - task: fetch
    name: TestNode
    config:
      retry: {max_retries: 4, initial_delay: 100ms, max_delay: 350ms}
`)
	require.NoError(t, err)
	j, err := LoadPipelineByJsonStrict(`{"pipeline":[{"task":"fetch","name":"TestNode","config":{"retry":{"max_retries":4,"initial_delay":"100ms","max_delay":350000000}}}]}`)
	require.NoError(t, err)
	require.Equal(t, y, j)
	p := buildConfig(t, *y)
	policy := p.GetTaskConfigure("fetch").Retry
	require.NotNil(t, policy)
	for index, want := range []time.Duration{100, 200, 350, 350} {
		assert.Equal(t, want*time.Millisecond, policy.Delay(index+1))
	}
	assert.Equal(t, 350*time.Millisecond, policy.Delay(500))
	policy.MaxDelay = 0
	assert.Equal(t, time.Duration(1<<63-1), policy.Delay(500))
}

func TestRetry_RejectsInvalidTiming(t *testing.T) {
	for _, tc := range []struct{ policy, field string }{
		{"initial_delay: -1s", "initial_delay"},
		{"max_delay: -1s", "max_delay"},
		{"max_delay: 1s, initial_delay: 2s", "max_delay"},
		{"attempt_timeout: -10ms", "attempt_timeout"},
	} {
		pc := parseConfig(t, "pipeline: [{task: invalid, name: TestNode, config: {retry: {max_retries: 2, "+tc.policy+"}}}]")
		_, err := NewPipeline(pc)
		assert.ErrorContains(t, err, tc.field)
	}
	pc := parseConfig(t, `pipeline: [{task: control, name: "@any", config: {retry: {max_retries: 2}}}]`)
	_, err := NewPipeline(pc)
	assert.ErrorContains(t, err, "retry")
}

func TestRetry_RejectsFractionalLimits(t *testing.T) {
	for _, n := range []string{"-0.5", "1.7", "1.0"} {
		raw := `{"pipeline":[{"task":"x","name":"TestNode","config":{"retry":{"max_retries":` + n + `}}}]}`
		_, err := LoadPipelineByYamlStrict(raw)
		assert.ErrorContains(t, err, "max_retries")
		_, err = LoadPipelineByJsonStrict(raw)
		assert.Error(t, err)
	}
}

func TestRetry_StrictNestedCount(t *testing.T) {
	_, err := LoadPipelineByYamlStrict(`
pipeline:
  - task: flow
    name: SubPipeline
    config:
      params:
        - name: PipelineConf
          type: literal
          literal:
            pipeline:
              - {task: leaf, name: TestNode, config: {retry: {max_retries: 1.0}}}
`)
	require.ErrorContains(t, err, "max_retries")
}

func TestRetry_ExhaustionRoutesOnce(t *testing.T) {
	for _, tc := range []struct {
		name, config         string
		attempts             int
		fallback, downstream starriver.TaskStatus
	}{
		{"disabled", "{}", 1, starriver.TaskStatusSuccess, starriver.TaskStatusSkipped},
		{"exhausted", "{retry: {max_retries: 2}}", 3, starriver.TaskStatusSuccess, starriver.TaskStatusSkipped},
		{"always pass", "{retry: {max_retries: 2}, always_pass: true}", 3, starriver.TaskStatusSkipped, starriver.TaskStatusSuccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var trace []int
			registerTask("AlwaysBusy", func(dc starriver.DataContext) starriver.Response {
				trace = append(trace, starriver.Attempt(dc))
				return helper.NewErrorResponse(errors.New("busy"))
			})
			r := runYAML(t, `
pipeline:
  - {task: call, name: AlwaysBusy, config: `+tc.config+`}
  - {task: fallback, name: "@not", depends: [{task: call}]}
  - {task: next, name: "@any", depends: [{task: call}]}
`, nil)
			require.NoError(t, r.Error)
			require.Len(t, trace, tc.attempts)
			assert.Equal(t, tc.attempts, trace[len(trace)-1])
			assert.Equal(t, starriver.TaskStatusFailure, r.State["call"])
			assert.Equal(t, tc.fallback, r.State["fallback"])
			assert.Equal(t, tc.downstream, r.State["next"])
		})
	}
}

func TestRetry_RejectsMisspelledErrorFilter(t *testing.T) {
	// A typo in only_transient must not enable retries for every error.
	const raw = `{"pipeline":[{"task":"read","name":"TestNode","config":{"retry":{"max_retries":1,"only_transiet":true}}}]}`
	for _, load := range []func(string) (*starriver.PipelineConf, error){
		LoadPipelineByYaml, LoadPipelineByYamlStrict, LoadPipelineByJson, LoadPipelineByJsonStrict,
	} {
		_, err := load(raw)
		assert.ErrorContains(t, err, "only_transiet")
	}
}

func TestRetry_AttemptNumberMustFitInInt(t *testing.T) {
	raw := fmt.Sprintf(`pipeline: [{task: send, name: TestNode, config: {retry: {max_retries: %d}}}]`, math.MaxInt)
	pc, err := LoadPipelineByYamlStrict(raw)
	require.NoError(t, err)
	_, err = NewPipeline(*pc)
	require.ErrorContains(t, err, "max_retries")
}
