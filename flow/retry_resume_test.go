package flow

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

func TestRetry_ResumeDoesNotResetBudget(t *testing.T) {
	var calls int
	unavailable := errors.New("still unavailable")
	registerTask("ResumeRetry", func(dc starriver.DataContext) starriver.Response {
		calls++
		switch calls {
		case 2, 3:
			return helper.NewBlockedDataResponse(map[string]any{"token": "saved"})
		case 4:
			if token, _ := dc.GetDependNodeValue("send", "token"); token != "saved" {
				return helper.NewErrorResponse(starriver.Permanent(errors.New("lost checkpoint")))
			}
		}
		return helper.NewErrorResponse(unavailable)
	})
	pc := parseConfig(t, `pipeline: [{task: send, name: ResumeRetry, config: {retry: {max_retries: 2}}}]`)
	first := runWorkflow(t, pc)
	second := resume(t, pc, first)
	final := resume(t, pc, second)
	require.ErrorIs(t, final.Error, unavailable)
	assert.Equal(t, 5, calls, "the second attempt was resumed twice, leaving one retry")
}

func TestRetry_RejectsImpossibleCheckpoint(t *testing.T) {
	calls := 0
	registerTask("BlockedRetry", func(starriver.DataContext) starriver.Response {
		calls++
		if calls == 1 {
			return helper.NewErrorResponse(errors.New("temporary"))
		}
		return helper.NewBlockedResponse()
	})
	pc := parseConfig(t, `pipeline: [{task: send, name: BlockedRetry, config: {retry: {max_retries: 1}}}]`)
	r := runWorkflow(t, pc)
	require.Equal(t, starriver.PipelineStatusBlocked, r.Status)
	for _, count := range []string{"-1", "2"} {
		bad := bytes.Replace(r.Snapshot, []byte(`\"Retries\":1`), []byte(`\"Retries\":`+count), 1)
		require.NotEqual(t, r.Snapshot, bad)
		store := NewSharedDataStore()
		require.NoError(t, store.Unmarshal(bad))
		_, _, err := Rebuild(context.Background(), pc, r.State, store, nil)
		assert.ErrorIs(t, err, ErrCheckpoint)
	}
}

func TestRetry_NestedLoopKeepsCompletedWork(t *testing.T) {
	var entered []string
	registerTask("BeginItem", func(dc starriver.DataContext) starriver.Response {
		item, _ := dc.Get("loop_item")
		entered = append(entered, item.(string))
		return helper.NewSuccessResponse()
	})
	var second int
	registerTask("RetryItem", func(dc starriver.DataContext) starriver.Response {
		item, _ := dc.Get("item")
		if item == "B" {
			second++
			switch second {
			case 1, 3:
				return helper.NewErrorResponse(errors.New("temporary"))
			case 2:
				return helper.NewBlockedResponse()
			}
		}
		return helper.NewSuccessDataResponse(map[string]any{"item": item})
	})
	conf, err := LoadPipelineByYamlStrict(`
concurrency: 1
result: [Results]
pipeline:
  - task: each
    name: Loop
    config:
      retry: {max_retries: 2}
      params:
        - {name: Items, type: literal, literal: [A, B]}
        - name: PipelineConf
          type: literal
          literal:
            result: [Result]
            pipeline:
              - {task: start, name: BeginItem}
              - task: nested
                name: SubPipeline
                depends: [{task: start}]
                config:
                  params:
                    - name: InputData
                      type: mapping
                      mapping: {item: {type: variable, variable: loop_item}}
                    - name: PipelineConf
                      type: literal
                      literal:
                        result: [item]
                        pipeline: [{task: work, name: RetryItem}]
`)
	require.NoError(t, err)
	r := resume(t, *conf, runWorkflow(t, *conf))
	require.NoError(t, r.Error)
	assert.Equal(t, []string{"A", "B"}, entered)
	assert.Equal(t, 4, second)
	assert.Equal(t, []map[string]any{
		{"Result": map[string]any{"item": "A"}},
		{"Result": map[string]any{"item": "B"}},
	}, r.Data["Results"])
}

func TestRetry_DynamicChildOverrides(t *testing.T) {
	pc := parseConfig(t, `
pipeline:
  - task: nested
    name: SubPipeline
    config:
      retry: {max_retries: 2}
      params: [{name: PipelineConf, type: variable, variable: child}]
`)
	for _, tc := range []struct {
		name, config string
		want         int
	}{
		{"inherited", "{}", 3},
		{"disabled", "{retry: {max_retries: 0}}", 1},
		{"override", "{retry: {max_retries: 1}}", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			registerTask("DynamicRetry", func(starriver.DataContext) starriver.Response {
				calls++
				return helper.NewErrorResponse(errors.New("retry me"))
			})
			child := parseConfig(t, "pipeline: [{task: start, name: \"@any\"}, {task: action, name: DynamicRetry, depends: [{task: start}], config: "+tc.config+"}]")
			result := runConfig(t, pc, map[string]any{"child": child})
			assert.ErrorContains(t, result.Error, "retry me")
			assert.Equal(t, tc.want, calls)
		})
	}
}

func TestRetry_AttemptNumberSurvivesResume(t *testing.T) {
	var trace []int
	registerTask("InspectAttempt", func(dc starriver.DataContext) starriver.Response {
		attempt := starriver.Attempt(dc)
		trace = append(trace, attempt)
		if attempt == 2 && dc.Pipeline().GetTaskStatus("read") == starriver.TaskStatusInit {
			return helper.NewBlockedResponse()
		}
		if attempt < 3 {
			return helper.NewErrorResponse(errors.New("busy"))
		}
		return helper.NewSuccessResponse()
	})
	pc := parseConfig(t, `pipeline: [{task: read, name: InspectAttempt, config: {retry: {max_retries: 2}}}]`)
	first := runWorkflow(t, pc)
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status)
	store := NewSharedDataStore()
	require.NoError(t, store.Unmarshal(first.Snapshot))
	dc, p, err := Rebuild(context.Background(), pc, first.State, store, nil)
	require.NoError(t, err)
	require.True(t, p.SetTaskStatus("read", starriver.TaskStatusBlocked))
	result := p.Run(dc)
	require.NoError(t, result.Error)
	assert.Equal(t, []int{1, 2, 2, 3}, trace)
}
