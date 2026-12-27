package core

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"sort"

	"github.com/hashicorp/go-multierror"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/internal/dag"
)

type GraphWalker struct {
	Pipeline  starriver.Pipeline
	budget    *budget
	executors map[string]starriver.Executable
}

// Parent and child limits both apply to leaf work. A container must never
// occupy a slot while waiting for its own children.
type budget struct {
	slots  chan struct{}
	parent *budget
}

func (b *budget) acquire(ctx context.Context) error {
	if b == nil {
		return nil
	}
	select {
	case b.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := b.parent.acquire(ctx); err != nil {
		<-b.slots
		return err
	}
	return nil
}

func (b *budget) release() {
	if b != nil {
		b.parent.release()
		<-b.slots
	}
}

// Capture the message while plugin calls are protected. Keep the original
// error in the chain for errors.Is and errors.As.
type componentError struct {
	message string
	cause   error
}

func (e componentError) Error() string { return e.message }
func (e componentError) Unwrap() error { return e.cause }

func (walker *GraphWalker) callback(dc starriver.DataContext, vertex dag.Vertex) (result dag.Result) {
	id := vertex.ID()
	ctx := dc.Context()
	if err := ctx.Err(); err != nil {
		return dag.Failure(err)
	}
	executable, ok := walker.executors[id]
	if !ok {
		if _, control := vertex.(dag.Node); !control {
			return dag.Failure(fmt.Errorf("missing executor for task %q", id))
		}
		return dag.Result{TaskState: dag.TaskState{Status: starriver.TaskStatusSuccess, Pass: true}}
	}
	slots := walker.budget
	if _, ok := executable.(ChildRunner); ok {
		slots = nil
	}
	if err := slots.acquire(ctx); err != nil {
		return dag.Failure(err)
	}
	ch := make(chan dag.Result, 1)
	go func() {
		defer slots.release()
		ch <- walker.invoke(dc, id, executable)
	}()
	select {
	case <-ctx.Done():
		return dag.Failure(dc.Err())
	case result = <-ch:
		if err := dc.Err(); err == context.DeadlineExceeded {
			return dag.Failure(err)
		}
		if err := ctx.Err(); err != nil {
			return dag.Failure(err)
		}
		return result
	}
}

// Read every plugin-owned value inside the recovery boundary. In particular,
// policy flags must never be written back into a reusable Response.
func (walker *GraphWalker) invoke(dc starriver.DataContext, id string, executable starriver.Executable) (result dag.Result) {
	defer func() {
		if r := recover(); r != nil {
			result = dag.Failure(fmt.Errorf("task %q panicked: %v", id, r))
		}
	}()
	if err := dc.Err(); err != nil {
		return dag.Failure(err)
	}
	resp := walker.execute(dc, executable)
	v := reflect.ValueOf(resp)
	if resp == nil || v.Kind() == reflect.Pointer && v.IsNil() {
		return dag.Failure(fmt.Errorf("task %q returned nil", id))
	}
	status := resp.GetStatus()
	switch status {
	case starriver.TaskStatusSuccess, starriver.TaskStatusFailure, starriver.TaskStatusBlocked, starriver.TaskStatusSkipped:
	default:
		return dag.Failure(fmt.Errorf("task %q returned invalid status %q", id, status))
	}
	task := dag.TaskState{Status: status, Pass: resp.IsPass(), Level: resp.GetFailureLevel(), Err: resp.GetError()}
	if status == starriver.TaskStatusFailure && task.Level < starriver.FailureLevelError {
		task.Level = starriver.FailureLevelError
	}
	if task.Err != nil {
		task.Err = componentError{message: task.Err.Error(), cause: task.Err}
	}
	return dag.Result{TaskState: task, Data: maps.Clone(resp.GetData()), Infrastructure: infrastructureError(task.Err)}
}

func (walker *GraphWalker) Walk(graph schedule, dc starriver.DataContext, run *dag.Execution) error {
	failures := graph.Walk(dc, run, walker.callback)
	ids := make([]string, 0, len(failures))
	for id := range failures {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var errs *multierror.Error
	for _, id := range ids {
		errs = multierror.Append(errs, fmt.Errorf("task %q: %w", id, failures[id]))
	}
	if errs == nil {
		return dc.Err()
	}
	return errs.ErrorOrNil()
}

func (walker *GraphWalker) execute(dc starriver.DataContext, executable starriver.Executable) (resp starriver.Response) {
	if after, ok := executable.(starriver.AfterExecute); ok {
		defer func() { after.After(dc, resp) }()
	}
	var param any
	if p, ok := executable.(starriver.WithParameters); ok {
		var err error
		ap := assembleParam{id: executable.ID()}
		tc := walker.Pipeline.GetTaskConfigure(executable.ID())
		if param, err = ap.prepareParameter(dc, tc.Params, p.ParameterNew()); err != nil {
			if _, container := executable.(ChildRunner); container {
				err = fmt.Errorf("%w: %w", ErrChildSetup, err)
			}
			return helper.NewErrorResponse(err)
		}
	}
	if be, ok := executable.(starriver.BeforeExecute); ok {
		be.Before(dc)
	}
	if err := dc.Err(); err != nil {
		return helper.NewErrorResponse(err)
	}
	resp = executable.Execute(dc, param)
	if resp == nil {
		return helper.NewErrorResponse(fmt.Errorf("task %q returned nil", executable.ID()))
	}
	if listener, ok := executable.(starriver.Listener); ok && resp.GetStatus() != starriver.TaskStatusBlocked {
		if resp.IsPass() && resp.GetFailureLevel() == starriver.FailureLevelNormal {
			listener.OnSuccess(dc, resp.GetData())
		} else {
			listener.OnFailure(dc, resp.GetError())
		}
	}
	return resp
}
