package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/internal/core"
	"github.com/thanksloving/starriver/internal/definition"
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
		Parallelism  parallelism            `json:"parallelism"`
		MaxLoop      int                    `json:"max_loop"`       // safeguard against infinite loops if items is too large
		BreakOnError bool                   `json:"break_if_error"` // break loop if sub-pipeline fails
	}
)

var _ starriver.Executable = (*loopComponent)(nil)

func (*loopComponent) ChildPipelineParameter() string { return definition.ChildParameter }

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
				Key:      definition.ChildParameter,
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
				Key:  "Parallelism",
				Desc: "并行执行的子流程数（默认: 1）",
				Type: reflect.Int,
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
		Parallelism:  1,
	}
}

// Literal and variable parameters both pass through the same JSON
// conversion when binding an integer to this named type.
type parallelism int

func (n *parallelism) UnmarshalJSON(data []byte) error {
	var workers int
	if err := json.Unmarshal(data, &workers); err != nil {
		return err
	}
	if workers < 1 {
		return fmt.Errorf("Parallelism must be positive")
	}
	*n = parallelism(workers)
	return nil
}

type iterations struct {
	dc                starriver.DataContext
	id                string
	param             *loopParam
	itemKey, indexKey string
	items             []any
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
	run := iterations{dc: dc, id: l.ID(), param: p, itemKey: itemKey, indexKey: indexKey, items: p.Items[:limit]}
	if err := core.TrackLoop(dc, l.ID(), run.items); err != nil {
		return helper.NewErrorResponse(err)
	}
	if p.Parallelism > 1 {
		return run.parallel()
	}
	return run.serial()
}

func (r *iterations) execute(ctx context.Context, i int, cp *core.ChildCheckpoint) (result starriver.Result, err error) {
	// Worker goroutines need their own boundary for custom factories,
	// stores and event handlers.
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%w: loop index %d panicked: %v", core.ErrChildSetup, i, v)
		}
	}()
	input := util.CloneConfig(r.param.InputData)
	if input == nil {
		input = make(map[string]any, 2)
	}
	input[r.itemKey], input[r.indexKey] = util.CloneConfig(r.items[i]), i
	result, err = core.RunChild(r.dc, core.ChildRequest{
		Context: ctx, TaskID: r.id, Definition: r.param.PipelineConf, Input: input,
		RequestID: fmt.Sprintf("%s-loop-%d", r.dc.GetRequestID(), i), Iteration: i + 1, Checkpoint: cp,
	})
	if err == nil && result.Status == starriver.PipelineStatusFailure {
		if r.param.BreakOnError || ctx.Err() != nil {
			err = result.Error
		} else {
			r.dc.Warnf("loop index %d failed: %v", i, result.Error)
		}
	}
	if err != nil {
		return result, fmt.Errorf("loop index %d: %w", i, err)
	}
	return result, nil
}

func (r *iterations) serial() starriver.Response {
	cp, err := core.LoadChild(r.dc, r.id)
	if err != nil {
		return helper.NewErrorResponse(err)
	}
	results := make([]map[string]any, 0, len(r.items))
	if cp != nil {
		if len(cp.Results) >= len(r.items) {
			return helper.NewErrorResponse(fmt.Errorf("%w: loop checkpoint outside current items", core.ErrCheckpoint))
		}
		results = append(results, cp.Results...)
	}
	for i := len(results); i < len(r.items); i++ {
		result, err := r.execute(r.dc.Context(), i, cp)
		if err != nil {
			return helper.NewErrorResponse(err)
		}
		cp = nil
		if result.Status == starriver.PipelineStatusBlocked {
			return core.BlockChild(r.dc, result, results)
		}
		results = append(results, result.Data)
	}
	return helper.NewSuccessDataResponse(map[string]any{"Results": results})
}

func (r *iterations) parallel() starriver.Response {
	cp, err := core.LoadParallel(r.dc, r.id, r.items)
	if err != nil {
		return helper.NewErrorResponse(err)
	}
	results := make([]map[string]any, len(r.items))
	count := len(r.items)
	if cp != nil {
		results = cp.Results
		count = len(cp.Pending)
	}
	ctx, cancel := context.WithCancelCause(r.dc.Context())
	defer cancel(nil)
	var next atomic.Int64
	var workers sync.WaitGroup
	var mu sync.Mutex
	pending := make(map[int]starriver.Result)
	// One writer per result slot. The number of goroutines is independent
	// of the input length when the configured limit is smaller.
	worker := func() {
		defer workers.Done()
		for ctx.Err() == nil {
			i := int(next.Add(1) - 1)
			if i >= len(r.items) {
				return
			}
			var previous *core.ChildCheckpoint
			if cp != nil {
				previous = cp.Pending[i]
				if previous == nil {
					continue
				}
			}
			result, err := r.execute(ctx, i, previous)
			if err != nil {
				cancel(err)
				return
			}
			if result.Status == starriver.PipelineStatusBlocked {
				mu.Lock()
				pending[i] = result
				mu.Unlock()
			} else {
				results[i] = result.Data
			}
		}
	}
	limit := core.ChildLimit(r.dc, min(int(r.param.Parallelism), count))
	for n := 0; n < limit; n++ {
		workers.Add(1)
		go worker()
	}
	workers.Wait()
	if err := context.Cause(ctx); err != nil {
		return helper.NewErrorResponse(err)
	}
	if len(pending) > 0 {
		return core.BlockParallel(r.dc, r.items, results, pending)
	}
	return helper.NewSuccessDataResponse(map[string]any{"Results": results})
}
