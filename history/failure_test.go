package history_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/flow"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/history"
)

func TestStore_PersistenceFailureStopsSuccessors(t *testing.T) {
	dir := t.TempDir()
	h := open(t, dir)
	pc := config(t, `
name: journal
pipeline:
  - {task: first, name: PersistFirst}
  - {task: second, name: PersistSecond, depends: [{task: first}]}
`)
	var started atomic.Int32
	register("PersistFirst", func(starriver.DataContext) starriver.Response {
		started.Add(1)
		return helper.NewSuccessDataResponse(map[string]any{"invalid": make(chan int)})
	})
	register("PersistSecond", func(starriver.DataContext) starriver.Response {
		t.Error("successor ran after a failed checkpoint")
		return helper.NewSuccessResponse()
	})
	ctx := context.Background()
	r := h.Run(ctx, "bad-input", pc, map[string]any{"invalid": make(chan int)})
	assert.ErrorIs(t, r.Error, flow.ErrCheckpoint)
	assert.Zero(t, started.Load())
	r = h.Run(ctx, "bad-output", pc, nil)
	assert.ErrorIs(t, r.Error, flow.ErrCheckpoint)
	assert.EqualValues(t, 1, started.Load())
	last, err := open(t, dir).Get("bad-output")
	require.NoError(t, err)
	assert.Equal(t, history.Running, last.Status)
	assert.Equal(t, starriver.TaskStatusInit, last.State["first"])
	list, err := h.List()
	require.NoError(t, err)
	assert.Len(t, list, 1)
}

func TestStore_AtomicWriteFailureAndCancellation(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "history")
	moved := filepath.Join(base, "moved")
	h := open(t, dir)
	register("RemoveDirectory", func(starriver.DataContext) starriver.Response {
		assert.NoError(t, os.Rename(dir, moved))
		return helper.NewSuccessResponse()
	})
	pc := config(t, `pipeline: [{task: start, name: RemoveDirectory}]`)
	r := h.Run(context.Background(), "write", pc, nil)
	assert.ErrorIs(t, r.Error, flow.ErrCheckpoint)
	record, err := open(t, moved).Get("write")
	require.NoError(t, err)
	assert.Equal(t, history.Running, record.Status)
	ctx, cancel := context.WithCancel(context.Background())
	register("CancelAndStop", func(dc starriver.DataContext) starriver.Response {
		cancel()
		<-dc.Done()
		return helper.NewErrorResponse(dc.Err())
	})
	pc = config(t, `pipeline: [{task: cancel, name: CancelAndStop}]`)
	h = open(t, dir)
	r = h.Run(ctx, "cancel", pc, nil)
	assert.ErrorIs(t, r.Error, context.Canceled)
	record, err = h.Get("cancel")
	require.NoError(t, err)
	assert.Equal(t, starriver.PipelineStatusFailure, record.Status)
	assert.Contains(t, record.Error, "context canceled")
	require.ErrorIs(t, h.Run(ctx, "never-ran", pc, nil).Error, context.Canceled)
	_, err = h.Get("never-ran")
	assert.True(t, errors.Is(err, os.ErrNotExist))
}

func TestStore_RecoveredBackoffIsCancelableAndReleasesSlot(t *testing.T) {
	h := open(t, t.TempDir())
	pc := config(t, `
name: backoff
concurrency: 1
pipeline:
  - {task: start, name: "@any"}
  - task: a_flaky
    name: SaveBackoff
    depends: [{task: start}]
    config: {retry: {max_retries: 1, initial_delay: 1h}}
  - {task: z_sibling, name: StopAfterRetry, depends: [{task: start}]}
`)
	var attempts, sibling atomic.Int32
	register("SaveBackoff", func(dc starriver.DataContext) starriver.Response {
		if attempts.Add(1) == 1 {
			return helper.NewErrorResponse(errors.New("try later"))
		}
		return helper.NewSuccessResponse()
	})
	register("StopAfterRetry", func(dc starriver.DataContext) starriver.Response {
		if sibling.Add(1) == 1 {
			// Simulate a stop immediately after the previous successful
			// checkpoint, which contains a retry due in an hour.
			return helper.NewSuccessDataResponse(map[string]any{"invalid": make(chan int)})
		}
		return helper.NewSuccessResponse()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first := h.Run(ctx, "retry", pc, nil)
	require.ErrorIs(t, first.Error, flow.ErrCheckpoint)
	require.EqualValues(t, 1, attempts.Load())
	ctx2, stop := context.WithTimeout(ctx, 300*time.Millisecond)
	defer stop()
	r := h.Resume(ctx2, "retry", pc, nil)
	assert.ErrorIs(t, r.Error, context.DeadlineExceeded)
	assert.EqualValues(t, 1, attempts.Load(), "did not honor the remaining retry delay")
	assert.EqualValues(t, 2, sibling.Load(), "waiting retry occupied a worker slot")
	assert.Equal(t, starriver.TaskStatusSuccess, r.State["z_sibling"])
}
