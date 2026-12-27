package repository

import (
	"fmt"
	"reflect"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/internal/core"
	"github.com/thanksloving/starriver/internal/util"
	"github.com/thanksloving/starriver/registry"
)

type (
	loopComponent struct {
		helper.SkeletonWithParameter
	}

	loopParam struct {
		Items        []interface{}          `json:"items"`
		PipelineConf starriver.PipelineConf `json:"pipeline_conf"`
		ItemKey      string                 `json:"item_key"`  // the key to store the current item in the sub-pipeline's data context
		IndexKey     string                 `json:"index_key"` // the key to store the current index in the sub-pipeline's data context
		InputData    map[string]interface{} `json:"input_data"`
		MaxLoop      int                    `json:"max_loop"`       // safeguard against infinite loops if items is too large
		BreakOnError bool                   `json:"break_if_error"` // break loop if sub-pipeline fails
	}
)

var _ starriver.Executable = (*loopComponent)(nil)

func (*loopComponent) ChildPipelineParameter() string { return "PipelineConf" }

func registerLoop() {
	registry.Register("Loop", "循环节点，对数组中的每个元素执行一个子流程",
		func(id string) starriver.Executable {
			return &loopComponent{helper.NewSkeletonWithParameter(id, &loopParam{})}
		},
		registry.Input([]starriver.InputParam{
			{
				Key:      "Items",
				Required: true,
				Desc:     "需要遍历的数组",
				Type:     reflect.Slice,
			},
			{
				Key:      "PipelineConf",
				Required: true,
				Desc:     "每次循环执行的子流程配置",
			},
			{
				Key:      "ItemKey",
				Required: false,
				Desc:     "传递当前元素到子流程的变量名（默认: loop_item）",
			},
			{
				Key:      "IndexKey",
				Required: false,
				Desc:     "传递当前索引到子流程的变量名（默认: loop_index）",
			},
			{
				Key:      "InputData",
				Required: false,
				Desc:     "传递给每次子流程的公共初始数据",
			},
			{
				Key:      "MaxLoop",
				Required: false,
				Desc:     "最大循环次数（默认: 不限制）",
			},
			{
				Key:      "BreakOnError",
				Required: false,
				Desc:     "如果子流程执行失败，是否中断循环（默认: true）",
			},
		}),
		registry.Output(map[string]starriver.OutputValue{
			"Results": {
				Desc: "所有子流程的执行结果数组",
				Type: reflect.Slice,
			},
		}),
	)
}

func (l *loopComponent) ParameterNew() interface{} {
	return &loopParam{
		ItemKey:      "loop_item",
		IndexKey:     "loop_index",
		BreakOnError: true,
	}
}

func (l *loopComponent) Execute(dc starriver.DataContext, param interface{}) starriver.Response {
	p := param.(*loopParam)
	if p.Items == nil || len(p.PipelineConf.Pipeline) == 0 {
		return helper.NewErrorResponse(fmt.Errorf("%w: Loop requires Items and PipelineConf", core.ErrChildSetup))
	}
	if p.MaxLoop < 0 {
		return helper.NewErrorResponse(fmt.Errorf("%w: MaxLoop cannot be negative", core.ErrChildSetup))
	}
	itemKey, indexKey := p.ItemKey, p.IndexKey
	if itemKey == "" {
		itemKey = "loop_item"
	}
	if indexKey == "" {
		indexKey = "loop_index"
	}
	if itemKey == indexKey {
		return helper.NewErrorResponse(fmt.Errorf("%w: ItemKey and IndexKey must be different", core.ErrChildSetup))
	}
	limit := len(p.Items)
	if p.MaxLoop > 0 && p.MaxLoop < limit {
		limit = p.MaxLoop
	}
	checkpoint, err := core.LoadChild(dc, l.ID())
	if err != nil {
		return helper.NewErrorResponse(err)
	}
	results := make([]map[string]any, 0, limit)
	if checkpoint != nil {
		if len(checkpoint.Results) >= limit {
			return helper.NewErrorResponse(fmt.Errorf("%w: loop checkpoint outside current items", core.ErrCheckpoint))
		}
		results = append(results, checkpoint.Results...)
	}
	for i := len(results); i < limit; i++ {
		input := util.CloneConfig(p.InputData)
		if input == nil {
			input = make(map[string]any, 2)
		}
		input[itemKey], input[indexKey] = p.Items[i], i
		requestID := fmt.Sprintf("%s-loop-%d", dc.GetRequestID(), i)
		result, err := core.RunChild(dc, core.ChildRequest{TaskID: l.ID(), Definition: p.PipelineConf, Input: input, RequestID: requestID, Checkpoint: checkpoint})
		if err != nil {
			return helper.NewErrorResponse(fmt.Errorf("loop index %d: %w", i, err))
		}
		checkpoint = nil
		switch result.Status {
		case starriver.PipelineStatusBlocked:
			return core.BlockChild(dc, result, results)
		case starriver.PipelineStatusFailure:
			if p.BreakOnError || dc.Err() != nil {
				return helper.NewErrorResponse(fmt.Errorf("loop index %d: %w", i, result.Error))
			}
			dc.Warnf("loop index %d failed: %v", i, result.Error)
		}
		results = append(results, result.Data)
	}
	return helper.NewSuccessDataResponse(map[string]any{"Results": results})
}
