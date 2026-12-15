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
	"github.com/thanksloving/starriver/registry"
)

func parseConfig(t *testing.T, raw string) starriver.PipelineConf {
	t.Helper()
	c, err := LoadPipelineByYaml(raw)
	require.NoError(t, err)
	return *c
}

func buildConfig(t *testing.T, pc starriver.PipelineConf) starriver.Pipeline {
	t.Helper()
	p, err := NewPipeline(pc)
	require.NoError(t, err)
	return p
}

func runWorkflow(t *testing.T, pc starriver.PipelineConf) starriver.Result {
	t.Helper()
	return runConfig(t, pc, nil)
}

func resume(t *testing.T, pc starriver.PipelineConf, r starriver.Result) starriver.Result {
	t.Helper()
	require.Equal(t, starriver.PipelineStatusBlocked, r.Status, "%v", r.Error)
	store := NewSharedDataStore()
	require.NoError(t, store.Unmarshal(r.Snapshot))
	dc, p, err := Rebuild(context.Background(), pc, r.State, store, nil)
	require.NoError(t, err)
	return p.Run(dc)
}

func gate(t *testing.T, pc starriver.PipelineConf) (starriver.Result, starriver.Result) {
	t.Helper()
	var block atomic.Bool
	registerTask("Gate", func(dc starriver.DataContext) starriver.Response {
		if block.Swap(false) {
			return helper.NewBlockedResponse()
		}
		return helper.NewSuccessResponse()
	})
	direct := runWorkflow(t, pc)
	block.Store(true)
	first := runWorkflow(t, pc)
	restored := resume(t, pc, first)
	t.Logf("direct=%s %v, blocked=%v, resumed=%s %v", direct.Status, direct.State, first.State, restored.Status, restored.State)
	return direct, restored
}

func TestResumeSkippedBranch(t *testing.T) {
	var count atomic.Int32
	registerTask("Charge", func(starriver.DataContext) starriver.Response { count.Add(1); return helper.NewSuccessResponse() })
	pc := parseConfig(t, `
pipeline:
  - {task: root, name: "@any"}
  - task: denied
    name: TestNode
    config: {skip_execution: true}
    depends:
      - task: root
        properties: {approved: false}
        condition: {key: approved, operator: "==", value: true}
  - {task: wait, name: Gate, depends: [{task: root}]}
  - {task: charge, name: Charge, depends: [{task: denied}, {task: wait}]}
`)
	direct, restored := gate(t, pc)
	assert.Equal(t, direct.State, restored.State)
	if count.Load() != 0 {
		t.Errorf("condition false but Charge ran %d time(s)", count.Load())
	}
}

func TestResumeUnhandledFailure(t *testing.T) {
	pc := parseConfig(t, `
pipeline:
  - {task: root, name: "@any"}
  - {task: fail, name: TestNode, depends: [{task: root}]}
  - {task: wait, name: Gate, depends: [{task: root}]}
  - task: branch
    name: TestNode
    depends:
      - task: wait
        properties: {enabled: false}
        condition: {key: enabled, operator: "==", value: true}
  - {task: join, name: "@any", depends: [{task: fail}, {task: branch}]}
`)
	a, b := gate(t, pc)
	require.Error(t, a.Error)
	require.Error(t, b.Error)
	assert.Equal(t, a.Error.Error(), b.Error.Error())
	assert.Equal(t, a.Status, b.Status)
}

func TestResponseIsolation(t *testing.T) {
	r := helper.NewErrorResponse(errors.New("failed"))
	registerTask("Reusable", func(starriver.DataContext) starriver.Response { return r })
	a := runWorkflow(t, parseConfig(t, "pipeline: [{task: a, name: Reusable, config: {always_pass: true}}]"))
	b := runWorkflow(t, parseConfig(t, "pipeline: [{task: b, name: Reusable}]"))
	require.NoError(t, a.Error)
	assert.ErrorContains(t, b.Error, "failed")
	assert.False(t, r.IsPass())
}

func TestWrongContext(t *testing.T) {
	a := buildConfig(t, parseConfig(t, "pipeline: [{task: a, name: TestNode}]"))
	b := buildConfig(t, parseConfig(t, "pipeline: [{task: a, name: TestNode, config: {skip_execution: true}}]"))
	dc := NewDataContext(context.Background(), b, nil)
	defer dc.Release()
	result := a.Run(dc)
	require.ErrorContains(t, result.Error, "does not belong")
	engine := NewRiverEngine()
	defer engine.Destroy()
	require.Error(t, engine.Run(dc, a).Error)
	assert.Equal(t, starriver.TaskStatusInit, b.GetTaskStatus("a"))
	assert.Equal(t, starriver.PipelineStatusInit, a.GetStatus())
}

func TestIncompleteState(t *testing.T) {
	var count atomic.Int32
	registerTask("Write", func(starriver.DataContext) starriver.Response { count.Add(1); return helper.NewSuccessResponse() })
	registerTask("StopOnce", func(dc starriver.DataContext) starriver.Response {
		if dc.Pipeline().GetTaskStatus("wait") == starriver.TaskStatusInit {
			return helper.NewBlockedResponse()
		}
		return helper.NewSuccessResponse()
	})
	pc := parseConfig(t, "pipeline: [{task: write, name: Write}, {task: wait, name: StopOnce, depends: [{task: write}]}]")
	a := runWorkflow(t, pc)
	delete(a.State, "write")
	store := NewSharedDataStore()
	if err := store.Unmarshal(a.Snapshot); err != nil {
		t.Fatal(err)
	}
	_, _, err := Rebuild(context.Background(), pc, a.State, store, nil)
	require.ErrorIs(t, err, ErrCheckpoint)
	assert.EqualValues(t, 1, count.Load())
}

func TestLoopSnapshotFailure(t *testing.T) {
	registerTask("NoJSON", func(dc starriver.DataContext) starriver.Response {
		dc.Set("bad", make(chan int))
		return helper.NewBlockedResponse()
	})
	pc := parseConfig(t, `
result: [Results]
pipeline:
  - task: loop
    name: Loop
    config:
      params:
        - {name: Items, type: literal, literal: [a]}
        - {name: BreakOnError, type: literal, literal: false}
        - {name: PipelineConf, type: literal, literal: {pipeline: [{task: child, name: NoJSON}]}}
`)
	r := runWorkflow(t, pc)
	require.ErrorIs(t, r.Error, ErrCheckpoint)
	assert.Equal(t, starriver.PipelineStatusFailure, r.Status)
}

func TestRegistryIsolation(t *testing.T) {
	registerTask("Metadata", func(starriver.DataContext) starriver.Response { return helper.NewSuccessResponse() })
	for _, c := range GetComponents() {
		if c.Name == "Metadata" {
			c.Executor = nil
		}
	}
	_, err := NewPipeline(parseConfig(t, "pipeline: [{task: m, name: Metadata}]"))
	if err != nil {
		t.Errorf("component list mutation changed build: %v", err)
	}
}

type sliceTask []string

func (sl sliceTask) ID() string { return sl[0] }

func (sl sliceTask) Execute(starriver.DataContext, any) starriver.Response {
	return helper.NewSuccessResponse()
}

func TestNonComparableComponent(t *testing.T) {
	registry.Register("SliceTask", "", func(id string) starriver.Executable { return sliceTask{id} })
	result := runYAML(t, "pipeline: [{task: slice, name: SliceTask}]", nil)
	require.NoError(t, result.Error)
}

func TestMissingInput(t *testing.T) {
	_, err := NewPipeline(parseConfig(t, "result: [Match]\npipeline: [{task: re, name: RegExp}]"))
	require.ErrorContains(t, err, "Expr")
}

func TestConcurrencyAfterTimeout(t *testing.T) {
	var busy, overlap atomic.Bool
	registerTask("Slow", func(dc starriver.DataContext) starriver.Response {
		busy.Store(true)
		<-dc.Done()
		// Model a worker that continues cleanup after its deadline.
		time.Sleep(25 * time.Millisecond)
		busy.Store(false)
		return helper.NewSuccessResponse()
	})
	registerTask("Next", func(starriver.DataContext) starriver.Response {
		overlap.Store(busy.Load())
		return helper.NewSuccessResponse()
	})
	pc := parseConfig(t, `
concurrency: 1
pipeline:
  - {task: s, name: Slow, config: {timeout: 50ms, always_pass: true}}
  - {task: n, name: Next, depends: [{task: s}]}
`)
	r := runWorkflow(t, pc)
	require.NoError(t, r.Error)
	assert.Equal(t, starriver.TaskStatusFailure, r.State["s"])
	assert.Equal(t, starriver.TaskStatusSuccess, r.State["n"])
	assert.False(t, overlap.Load())
}

type readStore struct {
	starriver.SharedDataStore
	deadline atomic.Bool
}

func (store *readStore) Get(ctx context.Context, k string) (any, bool) {
	_, ok := ctx.Deadline()
	store.deadline.Store(ok)
	return store.SharedDataStore.Get(ctx, k)
}

func TestStoreDeadline(t *testing.T) {
	store := &readStore{SharedDataStore: NewSharedDataStore()}
	registerTask("Lookup", func(dc starriver.DataContext) starriver.Response { dc.Get("data"); return helper.NewSuccessResponse() })
	p := buildConfig(t, parseConfig(t, "pipeline: [{task: read, name: Lookup, config: {timeout: 2s}}]"))
	r := p.Run(NewDataContext(context.Background(), p, nil, SetSharedDataStore(store)))
	require.NoError(t, r.Error)
	if !store.deadline.Load() {
		t.Error("storage call did not receive task deadline")
	}
}

func TestNodeTimeout(t *testing.T) {
	registerTask("SetDeadline", func(dc starriver.DataContext) starriver.Response {
		cancel := dc.WithTimeout(10 * time.Millisecond)
		defer cancel()
		<-dc.Done()
		return helper.NewSuccessResponse()
	})
	r := runWorkflow(t, parseConfig(t, "pipeline: [{task: wait, name: SetDeadline}]"))
	require.ErrorIs(t, r.Error, context.DeadlineExceeded)
}

func TestMissingChildComponent(t *testing.T) {
	pc := parseConfig(t, `
pipeline:
  - task: loop
    name: Loop
    config:
      params:
        - {name: Items, type: literal, literal: []}
        - {name: PipelineConf, type: literal, literal: {pipeline: [{task: child, name: Missing}]}}
`)
	_, err := NewPipeline(pc)
	require.ErrorContains(t, err, "Missing")
}

func TestInputPrecision(t *testing.T) {
	pc := parseConfig(t, `
result: [Result]
pipeline:
  - task: nested
    name: SubPipeline
    config:
      params:
        - name: PipelineConf
          type: literal
          literal:
            result: [text]
            pipeline:
              - task: render
                name: Template
                depends:
                  - task: start
                    properties: {id: 9007199254740993}
                config:
                  params:
                    - {name: Template, type: literal, literal: '{{ str "id" }}'}
                    - {name: OutputKey, type: literal, literal: text}
              - {task: start, name: "@any"}
`)
	r := runWorkflow(t, pc)
	require.NoError(t, r.Error)
	value := r.Data["Result"].(map[string]any)["text"]
	if value != "9007199254740993" {
		t.Errorf("nested YAML integer 9007199254740993 rendered as %v before any snapshot", value)
	}
}

type nilResponse struct{ starriver.Response }

func TestTypedNil(t *testing.T) {
	registerTask("NilPtr", func(starriver.DataContext) starriver.Response { var r *nilResponse; return r })
	r := runWorkflow(t, parseConfig(t, "pipeline: [{task: plugin, name: NilPtr}]"))
	require.ErrorContains(t, r.Error, "plugin")
}

// Two tasks read one reusable response. Neither plugin mutates it.
func TestConcurrentResponse(t *testing.T) {
	same := helper.NewErrorResponse(errors.New("reused"))
	registerTask("Share", func(starriver.DataContext) starriver.Response { return same })
	pc := parseConfig(t, `
concurrency: 2
pipeline:
  - {task: root, name: "@any"}
  - {task: a, name: Share, depends: [{task: root}], config: {always_pass: true}}
  - {task: b, name: Share, depends: [{task: root}], config: {always_pass: true}}
`)
	result := runWorkflow(t, pc)
	require.NoError(t, result.Error)
	assert.False(t, same.IsPass())
}

type badResponse struct{ starriver.Response }

func (badResponse) GetData() map[string]any { panic("broken getter") }

func TestResponse_GetterPanic(t *testing.T) {
	registerTask("BadGetter", func(starriver.DataContext) starriver.Response {
		return badResponse{helper.NewSuccessResponse()}
	})
	result := runYAML(t, "pipeline: [{task: bad, name: BadGetter}]", nil)
	require.ErrorContains(t, result.Error, "broken getter")
	assert.Equal(t, starriver.TaskStatusFailure, result.State["bad"])
}

func TestNodeTimeout_CancelsWaitForUnresponsiveExecutor(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	registerTask("Late", func(dc starriver.DataContext) starriver.Response {
		cancel := dc.WithTimeout(10 * time.Millisecond)
		defer cancel()
		<-release
		return helper.NewSuccessResponse()
	})
	pc := parseConfig(t, "pipeline: [{task: late, name: Late}]")
	p := buildConfig(t, pc)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result := p.Run(NewDataContext(ctx, p, nil))
	require.NoError(t, ctx.Err())
	assert.ErrorIs(t, result.Error, context.DeadlineExceeded)
}
