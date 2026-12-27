package flow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

func TestRebuild_VerifiesCheckpoint(t *testing.T) {
	registerTask("Pause", func(starriver.DataContext) starriver.Response { return helper.NewBlockedResponse() })
	pc := parseConfig(t, `pipeline: [{task: start, name: "@any"}, {task: pause, name: Pause, depends: [{task: start}]}]`)
	first := runWorkflow(t, pc)
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status)
	store := NewSharedDataStore()
	require.NoError(t, store.Unmarshal(first.Snapshot))
	ctx := context.Background()
	_, _, err := Rebuild(ctx, pc, first.State, nil, nil)
	require.ErrorIs(t, err, ErrCheckpoint)
	pc.Pipeline[0].Config.SkipExecution = true
	_, _, err = Rebuild(ctx, pc, first.State, store, nil)
	require.ErrorContains(t, err, "definition")
	pc.Pipeline[0].Config.SkipExecution = false
	first.State["start"] = starriver.TaskStatusInit
	_, _, err = Rebuild(ctx, pc, first.State, store, nil)
	require.ErrorContains(t, err, "state mismatch")
	store.SetCurrentNodeData(ctx, "", map[string]any{"starriver.execution": `{"Version":99}`})
	_, _, err = Rebuild(ctx, pc, first.State, store, nil)
	require.ErrorContains(t, err, "version")
}

func TestRebuild_LegacyDecisions(t *testing.T) {
	pc := parseConfig(t, `pipeline: [{task: start, name: TestNode}, {task: wait, name: TestNode, depends: [{task: start}]}]`)
	ctx := context.Background()
	store := NewSharedDataStore()
	require.NoError(t, store.Unmarshal([]byte(`{"data":{},"node_data":{}}`)))
	states := map[string]starriver.TaskStatus{"start": starriver.TaskStatusSuccess, "wait": starriver.TaskStatusBlocked}
	dc, _, err := Rebuild(ctx, pc, states, store, nil)
	require.NoError(t, err)
	dc.Release()
	states["start"] = starriver.TaskStatusFailure
	_, _, err = Rebuild(ctx, pc, states, store, nil)
	require.ErrorContains(t, err, "failure decision")
	pc.Pipeline[0].Config.SkipExecution = true
	states["start"] = starriver.TaskStatusSkipped
	_, _, err = Rebuild(ctx, pc, states, store, nil)
	require.ErrorContains(t, err, "skip decision")
}

func TestRebuild_DeferredFailureResolvedAfterTwoBlocks(t *testing.T) {
	attempts := 0
	registerTask("WaitTwice", func(starriver.DataContext) starriver.Response {
		attempts++
		if attempts < 3 {
			return helper.NewBlockedResponse()
		}
		return helper.NewSuccessResponse()
	})
	registerTask("FailedSource", func(starriver.DataContext) starriver.Response {
		return helper.NewErrorResponse(errors.New("source unavailable"))
	})
	pc := parseConfig(t, `
pipeline:
  - {task: root, name: "@any"}
  - {task: wait, name: WaitTwice, depends: [{task: root}]}
  - {task: fail, name: FailedSource, depends: [{task: root}]}
  - {task: join, name: "@any", depends: [{task: wait}, {task: fail}]}
`)
	first := runWorkflow(t, pc)
	second := resume(t, pc, first)
	third := resume(t, pc, second)
	require.NoError(t, third.Error)
	assert.Equal(t, starriver.PipelineStatusSuccess, third.Status)
	assert.Equal(t, starriver.TaskStatusFailure, third.State["fail"])
	assert.Equal(t, starriver.TaskStatusSuccess, third.State["join"])
}

func TestRebuild_ExactJSONNumbers(t *testing.T) {
	registerTask("SaveNumber", func(dc starriver.DataContext) starriver.Response {
		if dc.Pipeline().GetTaskStatus("pause") == starriver.TaskStatusInit {
			dc.Set("number", int64(9007199254740993))
			return helper.NewBlockedResponse()
		}
		return helper.NewSuccessResponse()
	})
	pc, err := LoadPipelineByJson(`{"result":["number"],"pipeline":[{"task":"pause","name":"SaveNumber"},{"task":"same","name":"@any","depends":[{"task":"pause","condition":{"key":"number","operator":"==","value":9007199254740993}}]},{"task":"different","name":"@any","depends":[{"task":"pause","condition":{"key":"number","operator":"==","value":9007199254740992}}]}]}`)
	require.NoError(t, err)
	result := resume(t, *pc, runWorkflow(t, *pc))
	require.NoError(t, result.Error)
	assert.Equal(t, json.Number("9007199254740993"), result.Data["number"])
	assert.Equal(t, starriver.TaskStatusSuccess, result.State["same"])
	assert.Equal(t, starriver.TaskStatusSkipped, result.State["different"])
}

func TestRebuild_PreservesCompletedJoinDecision(t *testing.T) {
	registerTask("Disable", func(dc starriver.DataContext) starriver.Response {
		dc.Set("enabled", false)
		return helper.NewSuccessResponse()
	})
	registerTask("Enable", func(dc starriver.DataContext) starriver.Response {
		dc.Set("enabled", true)
		return helper.NewSuccessResponse()
	})
	registerTask("Unavailable", func(starriver.DataContext) starriver.Response {
		return helper.NewErrorResponse(errors.New("source unavailable"))
	})
	pc := parseConfig(t, `
pipeline:
  - {task: root, name: Disable}
  - {task: fail, name: Unavailable, depends: [{task: root}]}
  - {task: wait, name: Gate, depends: [{task: root}]}
  - task: early
    name: "@any"
    depends:
      - {task: root}
      - {task: fail, condition: {key: enabled, operator: "==", value: true}}
  - {task: update, name: Enable, depends: [{task: early}]}
  - task: denied
    name: "@any"
    depends:
      - {task: wait, properties: {ok: false}, condition: {key: ok, operator: "==", value: true}}
  - {task: late, name: "@any", depends: [{task: fail}, {task: denied}]}
`)
	direct, restored := gate(t, pc)
	require.ErrorContains(t, direct.Error, "source unavailable")
	assert.Equal(t, direct.State, restored.State)
	assert.EqualError(t, restored.Error, direct.Error.Error())
}

type brokenError struct{ message string }

func (e *brokenError) Error() string { return e.message }

func TestRebuild_DeferredPluginError(t *testing.T) {
	registerTask("BrokenError", func(starriver.DataContext) starriver.Response {
		return helper.NewErrorResponse((*brokenError)(nil))
	})
	pc := parseConfig(t, `
pipeline:
  - {task: root, name: "@any"}
  - {task: wait, name: Gate, depends: [{task: root}]}
  - {task: fail, name: BrokenError, depends: [{task: root}]}
  - {task: join, name: "@any", depends: [{task: fail}, {task: wait}]}
`)
	direct, restored := gate(t, pc)
	require.NoError(t, direct.Error)
	require.NoError(t, restored.Error)
	assert.Equal(t, direct.State, restored.State)
}

func TestRebuild_DefinitionOwnedByPlan(t *testing.T) {
	registerTask("Freeze", func(starriver.DataContext) starriver.Response { return helper.NewBlockedResponse() })
	const raw = `pipeline: [{task: wait, name: Freeze}, {task: effect, name: "@any", depends: [{task: wait}]}]`
	pc := parseConfig(t, raw)
	p := buildConfig(t, pc)
	pc.Pipeline[1].Config.SkipExecution = true
	ctx := context.Background()
	first := p.Run(NewDataContext(ctx, p, nil))
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status)
	store := NewSharedDataStore()
	_, _, err := Rebuild(ctx, pc, first.State, store, nil)
	assert.ErrorIs(t, err, ErrCheckpoint)
	require.NoError(t, store.Unmarshal(first.Snapshot))
	_, _, err = Rebuild(ctx, pc, first.State, store, nil)
	assert.ErrorContains(t, err, "definition")
	dc, _, err := Rebuild(ctx, parseConfig(t, raw), first.State, store, nil)
	require.NoError(t, err)
	dc.Release()
}

func TestRebuild_PendingJoinKeepsConditions(t *testing.T) {
	registerTask("ChangeFlag", func(dc starriver.DataContext) starriver.Response {
		if dc.Pipeline().GetTaskStatus("wait") == starriver.TaskStatusInit {
			return helper.NewBlockedResponse()
		}
		dc.Set("allowed", true)
		return helper.NewSuccessResponse()
	})
	pc := parseConfig(t, `
pipeline:
  - {task: start, name: "@any"}
  - {task: wait, name: ChangeFlag, depends: [{task: start}]}
  - task: guarded
    name: TestNode
    config: {params: [{name: Pass, type: literal, literal: true}]}
    depends:
      - {task: wait}
      - {task: start, condition: {key: allowed, operator: "==", value: true}}
`)
	first := runConfig(t, pc, map[string]any{"allowed": false})
	result := resume(t, pc, first)
	require.NoError(t, result.Error)
	assert.Equal(t, starriver.TaskStatusSkipped, result.State["guarded"])
}

func TestRebuild_CompletedJoinCoversNewFailure(t *testing.T) {
	registerTask("FailAfterResume", func(dc starriver.DataContext) starriver.Response {
		if dc.Pipeline().GetTaskStatus("wait") == starriver.TaskStatusInit {
			return helper.NewBlockedResponse()
		}
		return helper.NewErrorResponse(errors.New("late failure"))
	})
	pc := parseConfig(t, `
pipeline:
  - {task: start, name: "@any"}
  - {task: wait, name: FailAfterResume, depends: [{task: start}]}
  - {task: join, name: "@any", depends: [{task: start}, {task: wait}]}
`)
	first := runWorkflow(t, pc)
	require.Equal(t, starriver.TaskStatusSuccess, first.State["join"])
	result := resume(t, pc, first)
	require.NoError(t, result.Error)
	assert.Equal(t, starriver.TaskStatusFailure, result.State["wait"])
}
