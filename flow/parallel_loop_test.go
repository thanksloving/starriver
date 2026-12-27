package flow

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

func parallelLoop(t testing.TB, component string, parallelism, concurrency int, stop bool) starriver.PipelineConf {
	t.Helper()
	pc, err := LoadPipelineByYamlStrict(fmt.Sprintf(`
name: batch
concurrency: %d
result: [Results]
pipeline:
  - task: items
    name: Loop
    config:
      params:
        - {name: Items, type: variable, variable: items}
        - {name: Parallelism, type: literal, literal: %d}
        - {name: BreakOnError, type: literal, literal: %t}
        - name: PipelineConf
          type: literal
          literal:
            name: each
            result: [value]
            pipeline: [{task: work, name: %q}]
`, concurrency, parallelism, stop, component))
	require.NoError(t, err)
	return *pc
}

func TestParallelLoop_BoundsAndOrdering(t *testing.T) {
	for _, limits := range [][2]int{{2, 10}, {8, 2}} {
		t.Run(fmt.Sprint(limits), func(t *testing.T) {
			entered := make(chan string, 4)
			release := make(chan struct{})
			var active, peak atomic.Int32
			registerTask("ParallelBound", func(dc starriver.DataContext) starriver.Response {
				item, _ := dc.Get("loop_item")
				n := active.Add(1)
				defer active.Add(-1)
				for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
				}
				entered <- item.(string)
				select {
				case <-release:
				case <-dc.Done():
					return helper.NewErrorResponse(dc.Err())
				}
				return helper.NewSuccessDataResponse(map[string]any{"value": item})
			})
			pc := parallelLoop(t, "ParallelBound", limits[0], limits[1], true)
			pc.Pipeline[0].Config.Params = append(pc.Pipeline[0].Config.Params, starriver.Param{Name: "MaxLoop", Type: starriver.ParamTypeLiteral, Literal: 3})
			p := buildConfig(t, pc)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var events []starriver.Event
			dc := NewDataContext(ctx, p, map[string]any{"items": []string{"a", "b", "c", "d"}}, SetObserver(func(e starriver.Event) { events = append(events, e) }))
			done := make(chan starriver.Result, 1)
			go func() { done <- p.Run(dc) }()
			for i := 0; i < 2; i++ {
				select {
				case <-entered:
				case r := <-done:
					t.Fatalf("did not overlap: %v", r.Error)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			close(release)
			r := <-done
			require.NoError(t, r.Error)
			assert.EqualValues(t, 2, peak.Load())
			assert.Equal(t, []map[string]any{{"value": "a"}, {"value": "b"}, {"value": "c"}}, r.Data["Results"])
			var children []string
			for _, e := range events {
				if e.Kind == starriver.EventPipelineStarted && e.Pipeline == "each" {
					children = append(children, e.ParentSpanID)
				}
			}
			require.Len(t, children, 3)
			assert.NotEmpty(t, children[0])
			assert.Equal(t, children[0], children[1])
		})
	}
}

func TestParallelLoop_OnlyBlockedItemsResume(t *testing.T) {
	var attempts [5]atomic.Int32
	registerTask("BlockParallel", func(dc starriver.DataContext) starriver.Response {
		item, _ := dc.Get("loop_item")
		i := int(item.(string)[0] - 'a')
		called := attempts[i].Add(1)
		if i == 1 && called <= 2 || i == 3 && called == 1 {
			return helper.NewBlockedResponse()
		}
		if i == 2 {
			return helper.NewErrorResponse(errors.New("business failure"))
		}
		return helper.NewSuccessDataResponse(map[string]any{"value": item})
	})
	pc := parallelLoop(t, "BlockParallel", 3, 5, false)
	first := runConfig(t, pc, map[string]any{"items": []string{"a", "b", "c", "d", "e"}})
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status, "%v", first.Error)
	for i := range attempts {
		assert.EqualValues(t, 1, attempts[i].Load())
	}
	second := resume(t, pc, first)
	require.Equal(t, starriver.PipelineStatusBlocked, second.Status, "%v", second.Error)
	final := resume(t, pc, second)
	require.NoError(t, final.Error)
	assert.Equal(t, []map[string]any{{"value": "a"}, {"value": "b"}, nil, {"value": "d"}, {"value": "e"}}, final.Data["Results"])
	for i, n := range []int{1, 3, 1, 2, 1} {
		assert.EqualValues(t, n, attempts[i].Load())
	}
	store := NewSharedDataStore()
	require.NoError(t, store.Unmarshal(first.Snapshot))
	dc, p, err := Rebuild(context.Background(), pc, first.State, store, map[string]any{"items": []string{"b", "a", "c", "d", "e"}})
	require.NoError(t, err)
	assert.ErrorIs(t, p.Run(dc).Error, ErrCheckpoint)
}

func TestParallelLoop_CancelsSiblingsOnFailure(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	want := errors.New("stop this loop")
	var count atomic.Int32
	registerTask("FailParallel", func(dc starriver.DataContext) starriver.Response {
		count.Add(1)
		idx, _ := dc.Get("loop_index")
		if idx == 0 {
			select {
			case <-started:
			case <-dc.Done():
			}
			return helper.NewErrorResponse(want)
		}
		if idx == 1 {
			close(started)
		}
		<-dc.Done()
		if idx == 1 {
			close(stopped)
		}
		return helper.NewErrorResponse(dc.Err())
	})
	p := buildConfig(t, parallelLoop(t, "FailParallel", 2, 8, true))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r := p.Run(NewDataContext(ctx, p, map[string]any{"items": []int{0, 1, 2, 3}}))
	assert.ErrorIs(t, r.Error, want)
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("sibling did not stop")
	}
	assert.EqualValues(t, 2, count.Load())
}

func TestParallelLoop_ValidatesAndHandlesEmptyInput(t *testing.T) {
	for _, invalid := range []int{-2, 0} {
		_, err := NewPipeline(parallelLoop(t, "@any", invalid, 1, false))
		assert.ErrorContains(t, err, "Parallelism")
	}
	pc := parallelLoop(t, "@any", 20, 1, false)
	r := runConfig(t, pc, map[string]any{"items": []string{}})
	require.NoError(t, r.Error)
	assert.Equal(t, []map[string]any{}, r.Data["Results"])
	pc.Pipeline[0].Config.Params[1] = starriver.Param{Name: "Parallelism", Type: starriver.ParamTypeVariable, Variable: "workers"}
	pc.Pipeline[0].Config.AlwaysPass = true
	r = runConfig(t, pc, map[string]any{"workers": 0, "items": []string{"a"}})
	assert.ErrorIs(t, r.Error, ErrChildSetup)
}

func TestParallelLoop_CancelAndIsolateInputs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{}, 4)
	var calls atomic.Int32
	registerTask("CancelParallel", func(dc starriver.DataContext) starriver.Response {
		value, _ := dc.Get("loop_item")
		input := value.(map[string]any)
		assert.Equal(t, "original", input["value"])
		input["value"] = "changed"
		calls.Add(1)
		started <- struct{}{}
		<-dc.Done()
		return helper.NewErrorResponse(dc.Err())
	})
	shared := map[string]any{"value": "original"}
	items := []any{shared, shared, shared, shared}
	p := buildConfig(t, parallelLoop(t, "CancelParallel", 200, 2, false))
	var children int
	dc := NewDataContext(ctx, p, map[string]any{"items": items}, SetObserver(func(e starriver.Event) {
		if e.Kind == starriver.EventPipelineStarted && e.Pipeline == "each" {
			children++
		}
	}))
	done := make(chan starriver.Result, 1)
	go func() { done <- p.Run(dc) }()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("workers did not start")
		}
	}
	cancel()
	select {
	case r := <-done:
		assert.ErrorIs(t, r.Error, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not stop")
	}
	assert.Equal(t, 2, children)
	assert.EqualValues(t, 2, calls.Load())
	assert.Equal(t, "original", shared["value"])
}

func TestParallelLoop_CheckpointFailureCannotBeIgnored(t *testing.T) {
	registerTask("BadParallelData", func(dc starriver.DataContext) starriver.Response {
		dc.Set("invalid", make(chan int))
		return helper.NewBlockedResponse()
	})
	pc := parallelLoop(t, "BadParallelData", 2, 4, false)
	pc.Pipeline[0].Config.AlwaysPass = true
	r := runConfig(t, pc, map[string]any{"items": []string{"a", "b"}})
	assert.ErrorIs(t, r.Error, ErrCheckpoint)
	assert.Equal(t, starriver.PipelineStatusFailure, r.Status)
}

func TestParallelLoop_CustomCodec(t *testing.T) {
	registerTask("ParallelCodec", func(dc starriver.DataContext) starriver.Response {
		if dc.Pipeline().GetTaskStatus("work") == starriver.TaskStatusInit {
			return helper.NewBlockedResponse()
		}
		item, _ := dc.Get("loop_item")
		return helper.NewSuccessDataResponse(map[string]any{"value": item})
	})
	codec := &countingCodec{}
	ctx := context.Background()
	pc := parallelLoop(t, "ParallelCodec", 2, 3, true)
	p := buildConfig(t, pc)
	first := p.Run(NewDataContext(ctx, p, map[string]any{"items": []string{"a", "b"}}, SetSharedDataStore(NewSharedDataStore(WithCodec(codec)))))
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status, "%v", first.Error)
	assert.EqualValues(t, 3, codec.saved.Load())
	restored := NewSharedDataStore(WithCodec(codec))
	require.NoError(t, restored.Unmarshal(first.Snapshot))
	dc, child, err := Rebuild(ctx, pc, first.State, restored, nil)
	require.NoError(t, err)
	r := child.Run(dc)
	require.NoError(t, r.Error)
	assert.EqualValues(t, 3, codec.restored.Load())
	assert.Equal(t, []map[string]any{{"value": "a"}, {"value": "b"}}, r.Data["Results"])
}

func BenchmarkLoopParallelism(b *testing.B) {
	registerTask("BenchmarkWait", func(dc starriver.DataContext) starriver.Response {
		time.Sleep(5 * time.Millisecond)
		return helper.NewSuccessDataResponse(map[string]any{"value": true})
	})
	for _, width := range []int{1, 2, 4} {
		b.Run(fmt.Sprintf("workers_%d", width), func(b *testing.B) {
			pc := parallelLoop(b, "BenchmarkWait", width, 4, true)
			data := map[string]any{"items": make([]int, 12)}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				p, err := NewPipeline(pc)
				if err != nil {
					b.Fatal(err)
				}
				r := p.Run(NewDataContext(context.Background(), p, data))
				if r.Error != nil {
					b.Fatal(r.Error)
				}
			}
		})
	}
}
