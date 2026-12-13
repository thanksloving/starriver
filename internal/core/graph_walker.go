package core

import (
	"fmt"
	"sort"

	"github.com/hashicorp/go-multierror"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/internal/dag"
)

type GraphWalker struct {
	Pipeline starriver.Pipeline
}

func (walker *GraphWalker) callback(dc starriver.DataContext, vertex dag.Vertex) (resp starriver.Response) {
	id := vertex.ID()
	tc := walker.Pipeline.GetTaskConfigure(id)
	defer func() {
		if resp == nil {
			resp = helper.NewErrorResponse(fmt.Errorf("task %q returned nil", id))
		}
		if resp.GetStatus() == starriver.TaskStatusBlocked {
			return
		}
		if tc.AlwaysPass {
			resp.SetPass(true)
		} else if tc.AbortIfError && resp.GetFailureLevel() > starriver.FailureLevelWarning {
			resp.SetFailureLevel(starriver.FailureLevelFatal)
		}
	}()
	ctx := dc.Context()
	if err := ctx.Err(); err != nil {
		return helper.NewErrorResponse(err)
	}
	executable, ok := vertex.(starriver.Executable)
	if !ok { // @any and @not are resolved by the scheduler.
		return helper.NewSuccessResponse()
	}
	ch := make(chan starriver.Response, 1)
	go func() {
		var result starriver.Response
		defer func() {
			if r := recover(); r != nil {
				result = helper.NewErrorResponse(fmt.Errorf("task %q panicked: %v", id, r))
			}
			ch <- result
		}()
		if ctx.Err() == nil {
			result = walker.execute(dc, executable)
		}
	}()
	select {
	case <-ctx.Done():
		return helper.NewErrorResponse(ctx.Err())
	case resp = <-ch:
		if err := ctx.Err(); err != nil {
			return helper.NewErrorResponse(err)
		}
		return resp
	}
}

func (walker *GraphWalker) Walk(graph dag.DAG, dc starriver.DataContext) error {
	responses := graph.Walk(dc, walker.callback)
	ids := make([]string, 0, len(responses))
	for id := range responses {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var errs *multierror.Error
	for _, id := range ids {
		resp := responses[id]
		if resp.GetFailureLevel() > starriver.FailureLevelWarning && !resp.IsPass() {
			err := resp.GetError()
			if err == nil {
				err = fmt.Errorf("failed without an error")
			}
			errs = multierror.Append(errs, fmt.Errorf("task %q: %w", id, err))
		}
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
