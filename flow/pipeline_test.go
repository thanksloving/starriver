package flow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/registry"
)

func runYAML(t *testing.T, config string, data map[string]any) starriver.Result {
	t.Helper()
	conf, err := LoadPipelineByYaml(config)
	require.NoError(t, err)
	return runConfig(t, *conf, data)
}

func runConfig(t *testing.T, conf starriver.PipelineConf, data map[string]any) starriver.Result {
	t.Helper()
	p, err := NewPipeline(conf)
	require.NoError(t, err)
	return p.Run(NewDataContext(context.Background(), p, data))
}

func TestPipeline_DependencyPropagation(t *testing.T) {
	const config = `
pipeline:
  - task: source
    name: TestNode
    config:
      params: [{name: Pass, type: variable, variable: pass}]
  - task: branch
    name: TestNode
    depends:
      - task: source
        condition: {key: level, operator: in, value: [2, 3]}
        properties: {level: 1}
  - task: leaf
    name: TestNode
    depends: [{task: branch}]
`
	for _, pass := range []bool{true, false} {
		result := runYAML(t, config, map[string]any{"pass": pass, "level": 2})
		assert.Equal(t, starriver.TaskStatusSkipped, result.State["branch"])
		assert.Equal(t, starriver.TaskStatusSkipped, result.State["leaf"])
		if pass {
			assert.NoError(t, result.Error)
		} else {
			assert.ErrorContains(t, result.Error, "just test error")
		}
	}
}

func TestPipeline_ConditionalAny(t *testing.T) {
	result := runYAML(t, `
pipeline:
  - task: root
    name: TestNode
    config: {skip_execution: true}
  - task: a
    name: TestNode
    config: {skip_execution: true}
    depends: [{task: root}]
  - task: b
    name: TestNode
    config: {skip_execution: true}
    depends: [{task: root}]
  - task: join
    name: "@any"
    depends:
      - task: a
        properties: {key: 1}
        condition: {key: key, type: "==", value: 0}
      - task: b
        properties: {key: 2}
        condition: {key: key, operator: "==", value: 2}
`, nil)
	assert.NoError(t, result.Error)
	assert.Equal(t, starriver.TaskStatusSuccess, result.State["join"])
}

func TestPipeline_NestedConfig(t *testing.T) {
	data, err := os.ReadFile("../sample/loop.yml")
	require.NoError(t, err)
	conf, err := LoadPipelineByYaml(string(data))
	require.NoError(t, err)
	encoded, err := json.Marshal(conf)
	require.NoError(t, err)
	jsonConf, err := LoadPipelineByJson(string(encoded))
	require.NoError(t, err)
	for _, pc := range []*starriver.PipelineConf{conf, jsonConf} {
		result := runConfig(t, *pc, nil)
		require.NoError(t, result.Error)
		assert.Equal(t, []map[string]any{{"Result": map[string]any{"line": "0=a"}}, {"Result": map[string]any{"line": "1=b"}}}, result.Data["Results"])
	}
}

type taskFunc struct {
	id  string
	run func(starriver.DataContext) starriver.Response
}

func (f taskFunc) ID() string                                                 { return f.id }
func (f taskFunc) Execute(dc starriver.DataContext, _ any) starriver.Response { return f.run(dc) }

func registerTask(name string, run func(starriver.DataContext) starriver.Response, options ...registry.RegisterOption) {
	registry.Register(name, "test", func(id string) starriver.Executable { return &taskFunc{id, run} }, options...)
}

func TestPipeline_LoopResume(t *testing.T) {
	var calls atomic.Int32
	registerTask("BlockSecond", func(dc starriver.DataContext) starriver.Response {
		item, _ := dc.Get("loop_item")
		if calls.Add(1) == 2 {
			return helper.NewBlockedResponse()
		}
		return helper.NewSuccessDataResponse(map[string]any{"value": item})
	})
	conf, err := LoadPipelineByYaml(`
result: [Results]
pipeline:
  - task: loop
    name: Loop
    config:
      params:
        - {name: Items, type: literal, literal: [a, b, c]}
        - {name: BreakOnError, type: literal, literal: false}
        - name: PipelineConf
          type: literal
          literal:
            result: [value]
            pipeline: [{task: child, name: BlockSecond}]
  - task: export
    name: ReShareDataNode
    depends: [{task: loop}]
    config:
      params: [{name: Data, type: literal, literal: {Results: Results}}]
  - task: fallback
    name: "@not"
    depends: [{task: loop}]
  - task: after
    name: TestNode
    depends: [{task: fallback}]
`)
	require.NoError(t, err)
	first := runConfig(t, *conf, nil)
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status, "%v", first.Error)
	assert.Equal(t, starriver.TaskStatusInit, first.State["fallback"])
	assert.Equal(t, starriver.TaskStatusInit, first.State["after"])
	snapshot := NewSharedDataStore()
	require.NoError(t, snapshot.Unmarshal(first.Snapshot))
	dc, p, err := Rebuild(context.Background(), *conf, first.State, snapshot, nil)
	require.NoError(t, err)
	second := p.Run(dc)
	require.NoError(t, second.Error)
	assert.Equal(t, starriver.PipelineStatusSuccess, second.Status)
	assert.Equal(t, starriver.TaskStatusBlocked, first.State["loop"])
	assert.Equal(t, starriver.TaskStatusSkipped, second.State["after"])
	assert.EqualValues(t, 4, calls.Load())
	assert.Equal(t, []map[string]any{{"value": "a"}, {"value": "b"}, {"value": "c"}}, second.Data["Results"])
}

func TestPipeline_DefaultTimeout(t *testing.T) {
	timeout := 10 * time.Millisecond
	registerTask("Deadline", func(dc starriver.DataContext) starriver.Response {
		<-dc.Done()
		return helper.NewSuccessResponse()
	}, registry.Timeout(&timeout))
	result := runYAML(t, "timeout: 1s\npipeline: [{task: slow, name: Deadline}]", nil)
	assert.ErrorIs(t, result.Error, context.DeadlineExceeded)
}

func TestPipeline_SnapshotError(t *testing.T) {
	registerTask("Unserializable", func(dc starriver.DataContext) starriver.Response {
		dc.Set("invalid", make(chan int))
		return helper.NewBlockedResponse()
	})
	result := runYAML(t, "pipeline: [{task: wait, name: Unserializable}]", nil)
	assert.Error(t, result.Error)
	assert.Equal(t, starriver.PipelineStatusFailure, result.Status)
}

func TestPipeline_Abort(t *testing.T) {
	errStop := errors.New("stop")
	registerTask("StopNow", func(dc starriver.DataContext) starriver.Response { return helper.NewErrorResponse(errStop) })
	result := runYAML(t, `
pipeline:
  - task: fail
    name: StopNow
    config: {abort_if_error: true}
  - task: fallback
    name: "@not"
    depends: [{task: fail}]
`, nil)
	assert.ErrorIs(t, result.Error, errStop)
	assert.Equal(t, starriver.TaskStatusInit, result.State["fallback"])
}

func TestPipeline_ResumeKeepsAdmissionAndChildState(t *testing.T) {
	var writes, attempts atomic.Int32
	registerTask("WriteChild", func(dc starriver.DataContext) starriver.Response {
		writes.Add(1)
		dc.Set("value", "updated")
		return helper.NewSuccessResponse()
	})
	registerTask("ReadChild", func(dc starriver.DataContext) starriver.Response {
		if attempts.Add(1) == 1 {
			return helper.NewBlockedDataResponse(map[string]any{"checkpoint": true})
		}
		return helper.NewSuccessResponse()
	})
	conf, err := LoadPipelineByYaml(`
result: [Result]
pipeline:
  - task: root
    name: "@any"
  - task: accepted
    name: "@any"
    depends:
      - task: root
        condition: {key: allow, operator: "==", value: true}
  - task: child
    name: SubPipeline
    depends:
      - task: accepted
        condition: {key: allow, operator: "==", value: true}
    config:
      params:
        - {name: InputData, type: literal, literal: {value: original}}
        - name: PipelineConf
          type: literal
          literal:
            result: [value, checkpoint]
            pipeline:
              - {task: write, name: WriteChild}
              - {task: wait, name: ReadChild, depends: [{task: write}]}
`)
	require.NoError(t, err)
	first := runConfig(t, *conf, map[string]any{"allow": true})
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status, "%v", first.Error)
	store := NewSharedDataStore()
	require.NoError(t, store.Unmarshal(first.Snapshot))
	dc, p, err := Rebuild(context.Background(), *conf, first.State, store, map[string]any{"allow": false})
	require.NoError(t, err)
	second := p.Run(dc)
	require.NoError(t, second.Error)
	assert.Equal(t, map[string]any{"value": "updated"}, second.Data["Result"])
	assert.EqualValues(t, 1, writes.Load())
	assert.EqualValues(t, 2, attempts.Load())
}

func TestNewPipeline_InvalidConfiguration(t *testing.T) {
	for _, config := range []string{
		"pipeline: []",
		"pipeline: [{task: a, name: TestNode}, {task: a, name: TestNode}]",
		"pipeline: [{task: a, name: TestNode, depends: [{task: b}]}]",
		"pipeline: [{task: a, name: TestNode, depends: [{task: a}]}]",
		"pipeline: [{task: a, name: TestNode, depends: [{task: b}]}, {task: b, name: TestNode, depends: [{task: a}]}]",
		"pipeline: [{task: a, name: '@bad'}]",
		"pipeline: [{task: a, name: '@not'}]",
		"pipeline: [{task: a, name: '@any'}, {task: b, name: '@not', depends: [{task: a}, {task: a}]}]",
		"pipeline: [{task: a, name: '@any'}, {task: b, name: TestNode, depends: [{task: a, condition: {key: x, operator: bad}}]}]",
		"concurrency: 0\npipeline: [{task: a, name: TestNode}]",
	} {
		conf, err := LoadPipelineByYaml(config)
		require.NoError(t, err)
		_, err = NewPipeline(*conf)
		assert.Error(t, err, config)
	}
}

func TestPipeline_CancelWhileBusy(t *testing.T) {
	started := make(chan struct{}, 4)
	registerTask("WaitForCancel", func(dc starriver.DataContext) starriver.Response {
		started <- struct{}{}
		<-dc.Done()
		return helper.NewErrorResponse(dc.Err())
	})
	conf, err := LoadPipelineByYaml(`
concurrency: 2
pipeline:
  - {task: root, name: "@any"}
  - {task: a, name: WaitForCancel, depends: [{task: root}]}
  - {task: b, name: WaitForCancel, depends: [{task: root}]}
  - {task: c, name: WaitForCancel, depends: [{task: root}]}
  - {task: d, name: WaitForCancel, depends: [{task: root}]}
`)
	require.NoError(t, err)
	p, err := NewPipeline(*conf)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan starriver.Result, 1)
	go func() { done <- p.Run(NewDataContext(ctx, p, nil)) }()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("workers did not start")
		}
	}
	cancel()
	result := <-done
	assert.ErrorIs(t, result.Error, context.Canceled)
	assert.Empty(t, started)
	var waiting int
	for _, state := range result.State {
		if state == starriver.TaskStatusInit {
			waiting++
		}
	}
	assert.Equal(t, 2, waiting)
}

func TestPipeline_AnyAllFailed(t *testing.T) {
	result := runYAML(t, `
pipeline:
  - {task: root, name: "@any"}
  - {task: a, name: TestNode, depends: [{task: root}]}
  - {task: b, name: TestNode, depends: [{task: root}]}
  - {task: join, name: "@any", depends: [{task: a}, {task: b}]}
  - {task: end, name: TestNode, depends: [{task: join}]}
`, nil)
	assert.Error(t, result.Error)
	assert.Equal(t, starriver.TaskStatusSkipped, result.State["join"])
	assert.Equal(t, starriver.TaskStatusSkipped, result.State["end"])
}

func TestPipeline_LoopFailurePolicy(t *testing.T) {
	const config = `
result: [Results]
pipeline:
  - task: loop
    name: Loop
    config:
      params:
        - {name: Items, type: literal, literal: [true, false, true]}
        - {name: BreakOnError, type: variable, variable: stop}
        - name: PipelineConf
          type: literal
          literal:
            result: [loop_index]
            pipeline:
              - task: check
                name: TestNode
                config:
                  params: [{name: Pass, type: variable, variable: loop_item}]
`
	assert.ErrorContains(t, runYAML(t, config, nil).Error, "index 1")
	result := runYAML(t, config, map[string]any{"stop": false})
	require.NoError(t, result.Error)
	assert.Equal(t, []map[string]any{{"loop_index": 0}, nil, {"loop_index": 2}}, result.Data["Results"])
}

func TestPipeline_NoLateWrites(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	registerTask("IgnoreCancel", func(dc starriver.DataContext) starriver.Response {
		close(started)
		<-release
		dc.Set("late", true)
		dc.Del("keep")
		dc.Infof("finished after cancellation")
		close(finished)
		return helper.NewSuccessResponse()
	})
	p, err := NewPipeline(starriver.PipelineConf{Pipeline: []starriver.Task{{ID: "worker", Name: "IgnoreCancel"}}})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dc := NewDataContext(ctx, p, map[string]any{"keep": true})
	done := make(chan starriver.Result, 1)
	go func() { done <- p.Run(dc) }()
	<-started
	cancel()
	select {
	case result := <-done:
		assert.ErrorIs(t, result.Error, context.Canceled)
	case <-time.After(time.Second):
		t.Error("pipeline did not return after cancellation")
	}
	close(release)
	<-finished
	_, ok := dc.Get("late")
	assert.False(t, ok)
	_, ok = dc.Get("keep")
	assert.True(t, ok)
}

func TestPipeline_JSONConditionAndTimeout(t *testing.T) {
	conf, err := LoadPipelineByJson(`{"timeout":"1s","pipeline":[{"task":"root","name":"@any"},{"task":"leaf","name":"@any","config":{"timeout":500000000},"depends":[{"task":"root","condition":{"key":"n","type":"==","value":2}}]}]}`)
	require.NoError(t, err)
	assert.Equal(t, time.Second, *conf.Timeout)
	assert.Equal(t, 500*time.Millisecond, *conf.Pipeline[1].Config.Timeout)
	result := runConfig(t, *conf, map[string]any{"n": 2})
	assert.Equal(t, starriver.TaskStatusSuccess, result.State["leaf"])
}

func TestPipeline_PanicAndNilResponse(t *testing.T) {
	registerTask("Panic", func(starriver.DataContext) starriver.Response { panic("bad task") })
	registerTask("Nil", func(starriver.DataContext) starriver.Response { return nil })
	for _, name := range []string{"Panic", "Nil"} {
		result := runYAML(t, "pipeline: [{task: bad, name: "+name+"}]", nil)
		assert.Error(t, result.Error)
		assert.Equal(t, starriver.TaskStatusFailure, result.State["bad"])
	}
}
