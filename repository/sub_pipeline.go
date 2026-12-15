package repository

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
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

func (*subPipelineComponent) ChildPipelineParameter() string { return "PipelineConf" }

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
	result, err := runChild(dc, s.ID(), p.PipelineConf, p.InputData, dc.GetRequestID(), checkpoint)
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
		return nil, fmt.Errorf("%w: missing data for blocked task %q", core.ErrCheckpoint, id)
	}
	var checkpoint childCheckpoint
	decoder := json.NewDecoder(bytes.NewBufferString(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&checkpoint); err != nil {
		return nil, fmt.Errorf("%w: restore task %q: %w", core.ErrCheckpoint, id, err)
	}
	if len(checkpoint.State) == 0 || len(checkpoint.Snapshot) == 0 {
		return nil, fmt.Errorf("%w: invalid data for task %q", core.ErrCheckpoint, id)
	}
	return &checkpoint, nil
}

func blockChild(child starriver.Result, results []map[string]any) starriver.Response {
	encoded, err := json.Marshal(childCheckpoint{State: child.State, Snapshot: child.Snapshot, Results: results})
	if err != nil {
		return helper.NewErrorResponse(fmt.Errorf("%w: save child: %w", core.ErrCheckpoint, err))
	}
	return helper.NewBlockedDataResponse(map[string]any{checkpointKey: string(encoded)})
}

func runChild(parent starriver.DataContext, taskID string, conf starriver.PipelineConf, input map[string]any, requestID string, checkpoint *childCheckpoint) (starriver.Result, error) {
	if checkpoint == nil {
		return core.RunChild(parent, taskID, conf, input, requestID, nil, nil)
	}
	return core.RunChild(parent, taskID, conf, input, requestID, checkpoint.State, checkpoint.Snapshot)
}
