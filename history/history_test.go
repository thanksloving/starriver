package history_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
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
	"github.com/thanksloving/starriver/registry"
)

type executable struct {
	helper.Skeleton
	run func(starriver.DataContext) starriver.Response
}

func (e executable) Execute(dc starriver.DataContext, _ any) starriver.Response { return e.run(dc) }
func register(name string, fn func(starriver.DataContext) starriver.Response) {
	registry.Register(name, "", func(id string) starriver.Executable { return executable{helper.NewSkeleton(id), fn} })
}

func open(t *testing.T, dir string) *history.Store {
	t.Helper()
	h, err := history.Open(dir)
	require.NoError(t, err)
	return h
}
func config(t *testing.T, yaml string) starriver.PipelineConf {
	t.Helper()
	pc, err := flow.LoadPipelineByYamlStrict(yaml)
	require.NoError(t, err)
	return *pc
}

func crashProcess(t *testing.T, key, dir string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), key+"="+dir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, ctx.Err(), "%s", out)
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, "%s", out)
	require.Equal(t, code, exit.ExitCode(), "%s", out)
}

func TestStore_ResumeAcrossProcesses(t *testing.T) {
	dir := os.Getenv("STARRIVER_CRASH_DIR")
	child := dir != ""
	if !child {
		dir = t.TempDir()
	}
	pc := config(t, `
name: orders
result: [report]
pipeline:
  - {task: invoice, name: WriteInvoice}
  - task: send
    name: SendInvoice
    depends: [{task: invoice}]
    config: {retry: {max_retries: 1}}
`)
	register("WriteInvoice", func(dc starriver.DataContext) starriver.Response {
		if !child {
			t.Error("completed invoice was re-executed")
		}
		invoice, _ := dc.Get("invoice")
		return helper.NewSuccessDataResponse(map[string]any{"number": invoice})
	})
	register("SendInvoice", func(dc starriver.DataContext) starriver.Response {
		if child {
			if starriver.Attempt(dc) == 1 {
				return helper.NewErrorResponse(errors.New("temporary"))
			}
			os.Exit(23)
		}
		assert.Equal(t, 2, starriver.Attempt(dc))
		num, _ := dc.Get("number")
		return helper.NewSuccessDataResponse(map[string]any{"report": num})
	})
	ctx := context.Background()
	if child {
		r := open(t, dir).Run(ctx, "daily", pc, map[string]any{"invoice": "doc-17"})
		t.Fatalf("expected to crash, got %v", r)
	}
	crashProcess(t, "STARRIVER_CRASH_DIR", dir, 23)
	h := open(t, dir)
	interrupted, err := h.Get("daily")
	require.NoError(t, err)
	assert.Equal(t, history.Running, interrupted.Status)
	assert.Equal(t, starriver.TaskStatusSuccess, interrupted.State["invoice"])
	assert.Equal(t, starriver.TaskStatusInit, interrupted.State["send"])
	result := h.Resume(ctx, "daily", pc, nil)
	require.NoError(t, result.Error)
	assert.Equal(t, "doc-17", result.Data["report"])
	record, err := open(t, dir).Get("daily")
	require.NoError(t, err)
	require.Len(t, record.Sessions, 2)
	assert.Equal(t, history.Interrupted, record.Sessions[0].Status)
	assert.Equal(t, starriver.PipelineStatusSuccess, record.Status)
	assert.Equal(t, result.Data, record.Data)
	assert.ErrorIs(t, h.Resume(ctx, "daily", pc, nil).Error, history.ErrNotResumable)
	assert.ErrorIs(t, h.Run(ctx, "daily", pc, nil).Error, history.ErrExists)
}

func TestStore_BlockedHistoryAndDefinitionMismatch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested")
	ctx := context.Background()
	var calls atomic.Int32
	register("AwaitApproval", func(dc starriver.DataContext) starriver.Response {
		calls.Add(1)
		if ok, _ := dc.Get("approved"); ok != true {
			return helper.NewBlockedResponse()
		}
		return helper.NewSuccessResponse()
	})
	pc := config(t, `
name: approval
pipeline:
  - {task: first, name: "@any"}
  - {task: gate, name: AwaitApproval, depends: [{task: first}]}
`)
	var events []starriver.Event
	observe := flow.SetObserver(func(e starriver.Event) { events = append(events, e) })
	r := open(t, dir).Run(ctx, "job-1", pc, nil, observe)
	require.NoError(t, r.Error)
	require.Equal(t, starriver.PipelineStatusBlocked, r.Status)
	h := open(t, dir)
	bad := pc
	bad.Name = "changed"
	assert.ErrorIs(t, h.Resume(ctx, "job-1", bad, nil).Error, flow.ErrCheckpoint)
	original, err := h.Get("job-1")
	require.NoError(t, err)
	assert.Len(t, original.Sessions, 1)
	assert.Equal(t, r.State, original.State)
	assert.Len(t, original.Events, len(events))
	r = h.Resume(ctx, "job-1", pc, map[string]any{"approved": true}, observe)
	require.NoError(t, r.Error)
	require.Equal(t, starriver.PipelineStatusSuccess, r.Status)
	assert.EqualValues(t, 2, calls.Load())
	reopened := open(t, dir)
	list, err := reopened.List()
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "job-1", list[0].ID)
	record, err := reopened.Get("job-1")
	require.NoError(t, err)
	assert.Equal(t, list[0], record.Summary)
	assert.Len(t, record.Sessions, 2)
	require.Len(t, record.Events, len(events))
	for i, e := range events {
		assert.Equal(t, e.SpanID, record.Events[i].SpanID)
		assert.Equal(t, "job-1", record.Events[i].TraceID)
	}
}

func TestStore_RunLockAndFailure(t *testing.T) {
	dir := t.TempDir()
	h := open(t, dir)
	other := open(t, dir)
	entered, release := make(chan struct{}), make(chan struct{})
	register("HoldRun", func(starriver.DataContext) starriver.Response {
		close(entered)
		<-release
		return helper.NewErrorResponse(errors.New("declined"))
	})
	pc := config(t, `pipeline: [{task: payment, name: HoldRun}]`)
	ctx := context.Background()
	done := make(chan starriver.Result, 1)
	go func() { done <- h.Run(ctx, "busy", pc, nil) }()
	select {
	case <-entered:
	case r := <-done:
		t.Fatalf("not started: %v", r.Error)
	}
	assert.ErrorIs(t, other.Resume(ctx, "busy", pc, nil).Error, history.ErrBusy)
	assert.ErrorIs(t, other.Run(ctx, "busy", pc, nil).Error, history.ErrBusy)
	record, err := other.Get("busy")
	assert.NoError(t, err)
	assert.Equal(t, history.Running, record.Status)
	close(release)
	assert.ErrorContains(t, (<-done).Error, "declined")
	record, err = other.Get("busy")
	require.NoError(t, err)
	assert.Equal(t, starriver.PipelineStatusFailure, record.Status)
	assert.Contains(t, record.Error, "declined")
	assert.ErrorIs(t, other.Resume(ctx, "busy", pc, nil).Error, history.ErrNotResumable)
}

func TestStore_InvalidOrCorruptRuns(t *testing.T) {
	dir := t.TempDir()
	h := open(t, dir)
	pc := config(t, `pipeline: [{task: root, name: "@any"}]`)
	for _, id := range []string{"", "..", "../escape", "x/y", "x\\y", "."} {
		assert.Error(t, h.Run(context.Background(), id, pc, nil).Error)
		_, err := h.Get(id)
		assert.Error(t, err)
	}
	_, err := h.Get("missing")
	assert.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, h.Run(context.Background(), "valid", pc, nil).Error)
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.NoError(t, os.WriteFile(files[0], []byte("{"), 0600))
	_, err = h.Get("valid")
	assert.ErrorIs(t, err, flow.ErrCheckpoint)
	assert.ErrorIs(t, h.Resume(context.Background(), "valid", pc, nil).Error, flow.ErrCheckpoint)
}

func TestStore_AdmittedConditionSurvivesCrash(t *testing.T) {
	dir := os.Getenv("STARRIVER_BRANCH_CRASH_DIR")
	child := dir != ""
	if !child {
		dir = t.TempDir()
	}
	h := open(t, dir)
	pc := config(t, `
pipeline:
  - {task: first, name: "@any"}
  - task: debit
    name: ConfirmDebit
    depends:
      - task: first
        condition: {key: approved, operator: "==", value: true}
`)
	register("ConfirmDebit", func(dc starriver.DataContext) starriver.Response {
		if child {
			os.Exit(25)
		}
		return helper.NewSuccessResponse()
	})
	ctx := context.Background()
	if child {
		r := h.Run(ctx, "conditional", pc, map[string]any{"approved": true})
		t.Fatalf("expected to crash: %v", r.Error)
	}
	crashProcess(t, "STARRIVER_BRANCH_CRASH_DIR", dir, 25)
	r := h.Resume(ctx, "conditional", pc, map[string]any{"approved": false})
	require.NoError(t, r.Error)
	assert.Equal(t, starriver.TaskStatusSuccess, r.State["debit"])
}

func TestStore_ProgressDoesNotWaitForExternalObserver(t *testing.T) {
	h := open(t, t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	delayed, release := make(chan struct{}), make(chan struct{})
	fastStarted := make(chan struct{})
	register("SlowRecord", func(starriver.DataContext) starriver.Response {
		select {
		case <-fastStarted:
		case <-ctx.Done():
		}
		return helper.NewSuccessResponse()
	})
	obs := func(e starriver.Event) {
		if e.Topology != nil {
			e.Topology.Tasks[0].ID = "observer copy"
		}
		if e.Kind == starriver.EventAttemptFinished && e.TaskID == "slow" {
			close(delayed)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	register("FastRecord", func(dc starriver.DataContext) starriver.Response {
		close(fastStarted)
		select {
		case <-delayed:
		case <-ctx.Done():
		}
		return helper.NewSuccessResponse()
	})
	register("CheckRecord", func(dc starriver.DataContext) starriver.Response {
		defer close(release)
		record, err := h.Get("ordered")
		if !assert.NoError(t, err) {
			return helper.NewErrorResponse(err)
		}
		assert.Equal(t, starriver.TaskStatusSuccess, record.State["fast"])
		found := false
		for _, e := range record.Events {
			if e.Kind == starriver.EventTaskFinished && e.TaskID == "fast" {
				found = true
			}
		}
		assert.True(t, found, "committed task is missing its event")
		return helper.NewSuccessResponse()
	})
	pc := config(t, `
name: delivery
pipeline:
  - {task: start, name: "@any"}
  - {task: slow, name: SlowRecord, depends: [{task: start}]}
  - {task: fast, name: FastRecord, depends: [{task: start}]}
  - {task: inspect, name: CheckRecord, depends: [{task: fast}]}
`)
	r := h.Run(ctx, "ordered", pc, nil, flow.SetObserver(obs))
	require.NoError(t, r.Error)
	record, err := h.Get("ordered")
	require.NoError(t, err)
	assert.Equal(t, "start", record.Events[0].Topology.Tasks[0].ID)
}
