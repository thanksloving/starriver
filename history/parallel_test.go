package history_test

import (
	"context"
	"fmt"
	"os"

	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/flow"
	"github.com/thanksloving/starriver/helper"
)

func TestStore_CrashDuringParallelLoop(t *testing.T) {
	dir := os.Getenv("STARRIVER_LOOP_CRASH_DIR")
	child := dir != ""
	if !child {
		dir = t.TempDir()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h := open(t, dir)
	pc := config(t, `
name: accounts
result: [Results]
pipeline:
  - task: batch
    name: Loop
    config:
      params:
        - {name: Items, type: variable, variable: items}
        - {name: Parallelism, type: literal, literal: 2}
        - name: PipelineConf
          type: literal
          literal:
            name: account
            result: [value]
            pipeline:
              - {task: compute, name: DurableCompute}
              - {task: deliver, name: DurableDeliver, depends: [{task: compute}]}
`)
	completed := make(chan struct{})
	var calls atomic.Int32
	register("DurableCompute", func(dc starriver.DataContext) starriver.Response {
		if !child {
			t.Error("repeated committed computation")
		}
		item, _ := dc.Get("loop_item")
		return helper.NewSuccessDataResponse(map[string]any{"report": fmt.Sprintf("%s-report", item)})
	})
	register("DurableDeliver", func(dc starriver.DataContext) starriver.Response {
		item, _ := dc.Get("loop_item")
		if !child {
			assert.Equal(t, "second", item)
		}
		if child && item == "second" {
			select {
			case <-completed:
				os.Exit(24)
			case <-ctx.Done():
				return helper.NewErrorResponse(ctx.Err())
			}
		}
		calls.Add(1)
		report, _ := dc.Get("report")
		return helper.NewSuccessDataResponse(map[string]any{"value": report})
	})
	if child {
		result := h.Run(ctx, "order", pc, map[string]any{"items": []string{"first", "second"}}, flow.SetObserver(func(e starriver.Event) {
			if e.Kind == starriver.EventPipelineFinished && e.Iteration == 1 {
				close(completed)
			}
		}))
		t.Fatalf("expected crash: %v", result.Error)
	}
	crashProcess(t, "STARRIVER_LOOP_CRASH_DIR", dir, 24)
	for _, items := range [][]string{{}, {"first"}, {"second", "first"}} {
		bad := h.Resume(ctx, "order", pc, map[string]any{"items": items})
		require.ErrorIs(t, bad.Error, flow.ErrCheckpoint)
		assert.Zero(t, calls.Load())
	}
	r := h.Resume(ctx, "order", pc, nil)
	require.NoError(t, r.Error)
	assert.EqualValues(t, 1, calls.Load())
	assert.Equal(t, []map[string]any{{"value": "first-report"}, {"value": "second-report"}}, r.Data["Results"])
}

func TestStore_InvalidOverridesLeaveBlockedRunResumable(t *testing.T) {
	register("DurableBlock", func(dc starriver.DataContext) starriver.Response {
		if dc.Pipeline().GetTaskStatus("wait") == starriver.TaskStatusInit {
			return helper.NewBlockedResponse()
		}
		return helper.NewSuccessResponse()
	})
	h := open(t, t.TempDir())
	pc := config(t, `
pipeline:
  - task: each
    name: Loop
    config:
      params:
        - {name: Items, type: variable, variable: items}
        - {name: Parallelism, type: literal, literal: 2}
        - name: PipelineConf
          type: literal
          literal:
            pipeline: [{task: wait, name: DurableBlock}]
`)
	type item struct {
		Z int
		A string
	}
	first := []item{{1, "first"}, {2, "second"}}
	ctx := context.Background()
	r := h.Run(ctx, "check", pc, map[string]any{"items": first})
	require.Equal(t, starriver.PipelineStatusBlocked, r.Status, "%v", r.Error)
	before, err := h.Get("check")
	require.NoError(t, err)
	bad := h.Resume(ctx, "check", pc, map[string]any{"items": []item{first[1], first[0]}})
	require.ErrorIs(t, bad.Error, flow.ErrCheckpoint)
	after, err := h.Get("check")
	require.NoError(t, err)
	assert.Equal(t, before, after)
	r = h.Resume(ctx, "check", pc, nil)
	require.NoError(t, r.Error)
	assert.Equal(t, starriver.PipelineStatusSuccess, r.Status)
}
