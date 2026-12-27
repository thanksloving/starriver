package repository

import (
	"fmt"
	"reflect"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/internal/core"
	"github.com/thanksloving/starriver/internal/definition"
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

func (*subPipelineComponent) ChildPipelineParameter() string { return definition.ChildParameter }

func registerSubPipeline() {
	registry.Register("SubPipeline", "子流程节点，允许在当前流程中嵌入并执行另一个流程",
		func(id string) starriver.Executable {
			return &subPipelineComponent{helper.NewSkeletonWithParameter(id, &subPipelineParam{})}
		},
		registry.Input([]starriver.InputParam{
			{
				Key:      definition.ChildParameter,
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
	checkpoint, err := core.LoadChild(dc, s.ID())
	if err != nil {
		return helper.NewErrorResponse(err)
	}
	result, err := core.RunChild(dc, core.ChildRequest{TaskID: s.ID(), Definition: p.PipelineConf, Input: p.InputData, RequestID: dc.GetRequestID(), Checkpoint: checkpoint})
	if err != nil {
		return helper.NewErrorResponse(err)
	}
	switch result.Status {
	case starriver.PipelineStatusBlocked:
		return core.BlockChild(dc, result, nil)
	case starriver.PipelineStatusFailure:
		return helper.NewErrorResponse(fmt.Errorf("subpipeline %q: %w", p.PipelineConf.Name, result.Error))
	}
	return helper.NewSuccessDataResponse(map[string]any{"Result": result.Data})
}
