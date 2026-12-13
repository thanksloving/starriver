package repository

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/internal/builtin"
	"github.com/thanksloving/starriver/internal/core"
	"github.com/thanksloving/starriver/registry"
)

type (
	subPipelineComponent struct {
		helper.SkeletonWithParameter
	}

	subPipelineParam struct {
		PipelineConf starriver.PipelineConf `json:"pipeline_conf"`
		InputData    map[string]interface{} `json:"input_data"`
	}
)

var _ starriver.Executable = (*subPipelineComponent)(nil)

func registerSubPipeline() {
	registry.Register("SubPipeline", "子流程节点，允许在当前流程中嵌入并执行另一个流程",
		func(id string) starriver.Executable {
			return &subPipelineComponent{helper.NewSkeletonWithParameter(id, &subPipelineParam{})}
		},
		registry.Input([]starriver.InputParam{
			{
				Key:      "PipelineConf",
				Required: true,
				Desc:     "子流程的配置 (starriver.PipelineConf)",
			},
			{
				Key:      "InputData",
				Required: false,
				Desc:     "传递给子流程的初始数据",
			},
		}),
		registry.Output(map[string]starriver.OutputValue{
			"Result": {
				Desc: "子流程的执行结果",
				Type: reflect.Map,
			},
		}),
	)
}

func (s *subPipelineComponent) Execute(dc starriver.DataContext, param interface{}) starriver.Response {
	p := param.(*subPipelineParam)
	checkpoint, err := loadChild(dc, s.ID())
	if err != nil {
		return helper.NewErrorResponse(err)
	}
	result, err := runChild(dc, p.PipelineConf, p.InputData, dc.GetRequestID(), checkpoint)
	if err != nil {
		return helper.NewErrorResponse(err)
	}
	switch result.Status {
	case starriver.PipelineStatusBlocked:
		return blockChild(result, nil)
	case starriver.PipelineStatusFailure:
		return helper.NewErrorResponse(fmt.Errorf("subpipeline %q: %w", p.PipelineConf.Name, result.Error))
	}
	return helper.NewSuccessDataResponse(map[string]any{"Result": result.Data})
}

// Child snapshots live in the blocked node's output, isolated from shared keys.
// The number of completed iterations is also the index to resume.
type childCheckpoint struct {
	State    map[string]starriver.TaskStatus
	Snapshot []byte
	Results  []map[string]any
}

const checkpointKey = "__starriver_child"

func loadChild(dc starriver.DataContext, id string) (*childCheckpoint, error) {
	if dc.Pipeline().GetTaskStatus(id) != starriver.TaskStatusBlocked {
		return nil, nil
	}
	raw, _ := dc.GetDependNodeValue(id, checkpointKey)
	encoded, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("missing checkpoint for blocked task %q", id)
	}
	var checkpoint childCheckpoint
	if err := json.Unmarshal([]byte(encoded), &checkpoint); err != nil {
		return nil, fmt.Errorf("restore task %q: %w", id, err)
	}
	if len(checkpoint.State) == 0 || len(checkpoint.Snapshot) == 0 {
		return nil, fmt.Errorf("invalid checkpoint for task %q", id)
	}
	return &checkpoint, nil
}

func blockChild(child starriver.Result, results []map[string]any) starriver.Response {
	encoded, err := json.Marshal(childCheckpoint{State: child.State, Snapshot: child.Snapshot, Results: results})
	if err != nil {
		return helper.NewErrorResponse(fmt.Errorf("save child checkpoint: %w", err))
	}
	return helper.NewBlockedDataResponse(map[string]any{checkpointKey: string(encoded)})
}

func runChild(parent starriver.DataContext, conf starriver.PipelineConf, input map[string]any, requestID string, checkpoint *childCheckpoint) (starriver.Result, error) {
	if err := parent.Err(); err != nil {
		return starriver.Result{}, err
	}
	status := starriver.PipelineStatusInit
	var states map[string]starriver.TaskStatus
	opts := []core.ContextOption{core.SetRequestID(requestID)}
	if checkpoint != nil {
		// Input was applied before the first run. The child may have updated or deleted it.
		input = nil
		status = starriver.PipelineStatusBlocked
		states = checkpoint.State
		store := builtin.NewSharedDataStore()
		if err := store.Unmarshal(checkpoint.Snapshot); err != nil {
			return starriver.Result{}, fmt.Errorf("restore child snapshot: %w", err)
		}
		opts = append(opts, core.SetSharedDataStore(store))
	}
	child, err := core.BuildPipeline(conf, status, states)
	if err != nil {
		return starriver.Result{}, fmt.Errorf("build child %q: %w", conf.Name, err)
	}
	dc := core.NewDataContext(parent.Context(), child, input, opts...)
	return child.Run(dc), nil
}
