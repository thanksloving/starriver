package flow

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/registry"
)

func TestChild_RecursiveDefinition(t *testing.T) {
	pc := parseConfig(t, `pipeline: [{task: child, name: SubPipeline, config: {params: [{name: PipelineConf, type: literal}]}}]`)
	pc.Pipeline[0].Config.Params[0].Literal = &pc
	_, err := NewPipeline(pc)
	require.ErrorContains(t, err, "nesting")
}

func TestChild_IsolatedExecutorsAndPinnedFactories(t *testing.T) {
	var calls atomic.Int32
	registry.Register("Stateful", "", func(id string) starriver.Executable {
		used := false
		return &taskFunc{id: id, run: func(dc starriver.DataContext) starriver.Response {
			if _, exists := dc.Get("used"); exists || used {
				return helper.NewErrorResponse(errors.New("reused state"))
			}
			used = true
			dc.Set("used", true)
			calls.Add(1)
			return helper.NewSuccessResponse()
		}}
	})
	pc := parseConfig(t, `
concurrency: 1
timeout: 2s
pipeline:
  - task: loop
    name: Loop
    config:
      params:
        - {name: Items, type: literal, literal: [a,b]}
        - {name: PipelineConf, type: literal, literal: {pipeline: [{task: leaf, name: Stateful}]}}
`)
	p := buildConfig(t, pc)
	registerTask("Stateful", func(starriver.DataContext) starriver.Response {
		return helper.NewErrorResponse(errors.New("replacement"))
	})
	engine := NewRiverEngine(func(e *RiverEngine) { e.WorkerConcurrency = 1 })
	defer engine.Destroy()
	var ends atomic.Int32
	events := &eventRecorder{end: func(starriver.DataContext) { ends.Add(1) }}
	r := engine.Run(NewDataContext(context.Background(), p, nil, SetChildEventHandler(events)), p)
	require.NoError(t, r.Error)
	assert.EqualValues(t, 2, calls.Load())
	assert.EqualValues(t, 2, ends.Load())
	assert.ErrorContains(t, runWorkflow(t, pc).Error, "replacement")
}

func TestChild_ParentLimitsLeafConcurrency(t *testing.T) {
	var active, maxActive atomic.Int32
	registerTask("Measure", func(dc starriver.DataContext) starriver.Response {
		n := active.Add(1)
		defer active.Add(-1)
		for old := maxActive.Load(); n > old && !maxActive.CompareAndSwap(old, n); old = maxActive.Load() {
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-dc.Done():
			return helper.NewErrorResponse(dc.Err())
		}
		return helper.NewSuccessResponse()
	})
	r := runYAML(t, `
concurrency: 1
timeout: 2s
pipeline:
  - task: nested
    name: SubPipeline
    config:
      params:
        - name: PipelineConf
          type: literal
          literal:
            concurrency: 3
            pipeline:
              - {task: root, name: "@any"}
              - {task: a, name: Measure, depends: [{task: root}]}
              - {task: b, name: Measure, depends: [{task: root}]}
              - {task: c, name: Measure, depends: [{task: root}]}
`, nil)
	require.NoError(t, r.Error)
	assert.EqualValues(t, 1, maxActive.Load())
}

func TestChild_DynamicDefinition(t *testing.T) {
	pc := parseConfig(t, `pipeline: [{task: child, name: SubPipeline, config: {params: [{name: PipelineConf, type: variable, variable: child}]}}]`)
	require.ErrorContains(t, runConfig(t, pc, nil).Error, "child")
	child := parseConfig(t, `pipeline: [{task: task, name: "@any"}]`)
	require.NoError(t, runConfig(t, pc, map[string]any{"child": child}).Error)
}

func TestBuild_ParameterValidation(t *testing.T) {
	for _, tc := range []struct{ params, want string }{
		{"[{name: Pass, type: invalid}]", "unsupported"},
		{"[{name: Pass, type: literal, literal: 3}]", "bool"},
		{"[{name: Pass, type: variable}]", "variable name"},
		{"[{name: Other, type: literal, literal: true}]", "unknown parameter"},
		{"[{name: Pass, type: literal, literal: true}, {name: Pass, type: literal, literal: false}]", "duplicate parameter"},
	} {
		pc := parseConfig(t, "pipeline: [{task: check, name: TestNode, config: {params: "+tc.params+"}}]")
		_, err := NewPipeline(pc)
		assert.ErrorContains(t, err, tc.want)
	}
}

type countingCodec struct {
	saved, restored atomic.Int32
}

func (c *countingCodec) Marshal(v any) ([]byte, error) {
	c.saved.Add(1)
	return json.Marshal(v)
}

func (c *countingCodec) Unmarshal(data []byte, v any) error {
	c.restored.Add(1)
	return json.Unmarshal(data, v)
}

func TestChild_InheritsSnapshotCodec(t *testing.T) {
	registerTask("PauseChild", func(dc starriver.DataContext) starriver.Response {
		if dc.Pipeline().GetTaskStatus("leaf") == starriver.TaskStatusInit {
			return helper.NewBlockedResponse()
		}
		return helper.NewSuccessResponse()
	})
	pc := parseConfig(t, `
pipeline:
  - task: nested
    name: SubPipeline
    config:
      params:
        - {name: PipelineConf, type: literal, literal: {pipeline: [{task: leaf, name: PauseChild}]}}
`)
	codec := &countingCodec{}
	p := buildConfig(t, pc)
	ctx := context.Background()
	first := p.Run(NewDataContext(ctx, p, nil, SetSharedDataStore(NewSharedDataStore(WithCodec(codec)))))
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status, "%v", first.Error)
	require.EqualValues(t, 2, codec.saved.Load())
	restored := NewSharedDataStore(WithCodec(codec))
	require.NoError(t, restored.Unmarshal(first.Snapshot))
	dc, child, err := Rebuild(ctx, pc, first.State, restored, nil)
	require.NoError(t, err)
	result := child.Run(dc)
	require.NoError(t, result.Error)
	require.Equal(t, starriver.PipelineStatusSuccess, result.Status)
	assert.EqualValues(t, 2, codec.restored.Load())
}

type editParams struct{ Bag map[string]any }
type editLiteral struct{ helper.SkeletonWithParameter }

func (*editLiteral) Execute(_ starriver.DataContext, input any) starriver.Response {
	values := input.(*editParams).Bag["items"].([]any)
	old := values[0]
	values[0] = "changed"
	return helper.NewSuccessDataResponse(map[string]any{"old": old})
}

func TestChild_IsolatedLiterals(t *testing.T) {
	registry.Register("EditLiteral", "", func(id string) starriver.Executable {
		return &editLiteral{helper.NewSkeletonWithParameter(id, &editParams{})}
	})
	pc := parseConfig(t, `
result: [Results]
pipeline:
  - task: loop
    name: Loop
    config:
      params:
        - {name: Items, type: literal, literal: [a, b]}
        - name: PipelineConf
          type: literal
          literal:
            result: [old]
            pipeline:
              - task: edit
                name: EditLiteral
                config:
                  params: [{name: Bag, type: literal, literal: {items: [initial]}}]
`)
	results := make(chan starriver.Result, 2)
	for i := 0; i < 2; i++ {
		p := buildConfig(t, pc)
		go func() { results <- p.Run(NewDataContext(context.Background(), p, nil)) }()
	}
	for i := 0; i < 2; i++ {
		r := <-results
		require.NoError(t, r.Error)
		assert.Equal(t, []map[string]any{{"old": "initial"}, {"old": "initial"}}, r.Data["Results"])
	}
}

func TestChild_ErrorsSurviveLoopPolicies(t *testing.T) {
	registerTask("BadSnapshot", func(dc starriver.DataContext) starriver.Response {
		dc.Set("bad", make(chan int))
		return helper.NewBlockedResponse()
	})
	for _, tc := range []struct {
		name, want string
		kind       error
	}{
		{"UnregisteredChild", "unknown component", ErrChildSetup},
		{"BadSnapshot", "checkpoint", ErrCheckpoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runYAML(t, `
pipeline:
  - task: loop
    name: Loop
    config:
      params:
        - {name: Items, type: literal, literal: [{pipeline: [{task: leaf, name: `+tc.name+`}]}]}
        - {name: BreakOnError, type: literal, literal: false}
        - name: PipelineConf
          type: literal
          literal:
            pipeline:
              - task: child
                name: SubPipeline
                config:
                  always_pass: true
                  params: [{name: PipelineConf, type: variable, variable: loop_item}]
  - {task: fallback, name: "@not", depends: [{task: loop}]}
`, nil)
			require.ErrorContains(t, r.Error, tc.want)
			assert.ErrorIs(t, r.Error, tc.kind)
			assert.Equal(t, starriver.PipelineStatusFailure, r.Status)
			assert.Equal(t, starriver.TaskStatusInit, r.State["fallback"])
		})
	}
}

func TestPipeline_ConfigurationAccessorsReturnCopies(t *testing.T) {
	registry.Register("ConfigWriter", "", func(id string) starriver.Executable {
		return &editLiteral{helper.NewSkeletonWithParameter(id, &editParams{})}
	})
	pc := parseConfig(t, `
env: {scope: [local]}
result: [old]
pipeline:
  - task: edit
    name: ConfigWriter
    config:
      params: [{name: Bag, type: literal, literal: {items: [initial]}}]
`)
	p := buildConfig(t, pc)
	p.GetTaskConfigure("edit").Params[0].Literal.(map[string]any)["items"].([]any)[0] = "changed"
	first, _ := p.Env("scope")
	first.([]any)[0] = "changed"
	second, _ := p.Env("scope")
	assert.Equal(t, []any{"local"}, second)
	r := p.Run(NewDataContext(context.Background(), p, nil))
	require.NoError(t, r.Error)
	assert.Equal(t, "initial", r.Data["old"])
	assert.Equal(t, "initial", pc.Pipeline[0].Config.Params[0].Literal.(map[string]any)["items"].([]any)[0])
}
