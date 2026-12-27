package core

import (
	"fmt"
	"sync"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/dag"
	"github.com/thanksloving/starriver/internal/observe"
	"github.com/thanksloving/starriver/internal/util"
)

var (
	_ starriver.Pipeline = (*pipeline)(nil)
)

type pipeline struct {
	*plan
	status    starriver.PipelineStatus
	walker    GraphWalker
	lock      sync.RWMutex
	started   bool
	execution *dag.Execution
	traceID   string // Root trace restored from a checkpoint, if any.
}

func (p *pipeline) GetName() string {
	return p.definition.Name
}

func (p *pipeline) GetTaskConfigure(taskId string) starriver.TaskConfigure {
	if config, ok := p.configs[taskId]; ok {
		if child, ok := p.children[taskId]; ok {
			config.Retry = child.source.retry
		}
		return util.CloneConfig(config)
	}
	return starriver.TaskConfigure{}
}

func (p *pipeline) GetStatus() starriver.PipelineStatus {
	p.lock.RLock()
	defer p.lock.RUnlock()
	return p.status
}

func (p *pipeline) Env(key string) (interface{}, bool) {
	if p.definition.Env == nil {
		return nil, false
	}
	val, ok := p.definition.Env[key]
	return util.CloneConfig(val), ok
}

func (p *pipeline) GetTaskStatus(taskID string) starriver.TaskStatus {
	return p.execution.Task(taskID).Status
}

func (p *pipeline) SetTaskStatus(taskID string, state starriver.TaskStatus) bool {
	p.lock.Lock()
	defer p.lock.Unlock()
	if p.started {
		return false
	}
	current := p.execution.Task(taskID)
	if current.Status != starriver.TaskStatusInit && current.Status != starriver.TaskStatusBlocked {
		return false
	}
	record := dag.TaskState{Status: state}
	cfg := p.configs[taskID]
	switch state {
	case starriver.TaskStatusSuccess:
		record.Pass = true
	case starriver.TaskStatusSkipped:
		record.Pass = cfg.SkipExecution
	case starriver.TaskStatusFailure:
		record.Pass = cfg.AlwaysPass
		record.Level = starriver.FailureLevelError
	case starriver.TaskStatusInit, starriver.TaskStatusBlocked:
		// Reaffirming a pending status must not refill the retry budget or
		// re-evaluate already decided conditions after a rebuild.
		record.Retries, record.Matches = current.Retries, current.Matches
	default:
		return false
	}
	p.execution.Set(taskID, record)
	return true
}

func (p *pipeline) assembleResult(dataContext starriver.DataContext) map[string]interface{} {
	if len(p.definition.Result) == 0 {
		return nil
	}
	data := make(map[string]interface{})
	leaves, _ := p.graph.Leaves()
	getResultFunc := func(key string) (interface{}, bool) {
		// 获得叶子节点的结果，优先看看是不是在叶子节点里
		for _, leaf := range leaves {
			if val, ok := dataContext.GetDependNodeValue(leaf.ID(), key); ok {
				return val, true
			}
		}
		if val, ok := dataContext.Get(key); ok {
			return val, true
		}
		return nil, false
	}
	for _, key := range p.definition.Result {
		if val, ok := getResultFunc(key); ok {
			data[key] = val
		} else {
			dataContext.Errorf("[pipeline]%q result key %q not exist", p.definition.Name, key)
		}
	}
	return data
}

// CheckContext rejects mismatches before dispatch or lifecycle callbacks.
func CheckContext(dc starriver.DataContext, target starriver.Pipeline) error {
	if dc == nil || target == nil {
		return fmt.Errorf("pipeline and data context are required")
	}
	if p, ok := target.(*pipeline); ok && dc.Pipeline() != p {
		return fmt.Errorf("data context does not belong to pipeline %q", p.definition.Name)
	}
	return nil
}

func (p *pipeline) Run(dc starriver.DataContext) starriver.Result {
	return p.run(dc, nil)
}

func (p *pipeline) run(dc starriver.DataContext, span *observe.Span) (result starriver.Result) {
	if err := CheckContext(dc, p); err != nil {
		return starriver.Result{Status: starriver.PipelineStatusFailure, Error: err}
	}
	p.lock.Lock()
	if p.started {
		p.lock.Unlock()
		return starriver.Result{Status: starriver.PipelineStatusFailure, Error: fmt.Errorf("pipeline %q already started", p.definition.Name)}
	}
	p.started = true
	p.lock.Unlock()
	defer dc.Release()
	if span == nil && dc.Value(forwardedRunKey{}) == p {
		span = observe.FromContext(dc.Context())
	}
	if span == nil {
		span = StartObservation(dc, p, nil)
		if span != nil {
			defer func() { span.FinishPipeline(result) }()
		}
	}
	span.Bind(dc)
	defer func() {
		p.lock.Lock()
		defer p.lock.Unlock()
		p.status = result.Status
	}()
	if p.definition.Timeout != nil {
		cancel := dc.WithTimeout(*p.definition.Timeout)
		defer cancel()
	}
	result.Error = p.walker.Walk(p.graph, dc, p.execution)
	tasks := p.execution.Snapshot()
	result.State = make(map[string]starriver.TaskStatus, len(tasks))
	for id, task := range tasks {
		result.State[id] = task.Status
	}
	if result.Error != nil {
		result.Status = starriver.PipelineStatusFailure
		return
	}
	for _, state := range result.State {
		if state == starriver.TaskStatusBlocked {
			result.Status = starriver.PipelineStatusBlocked
			snapshot, err := p.checkpoint(dc, tasks)
			if err != nil {
				result.Status = starriver.PipelineStatusFailure
				result.Error = fmt.Errorf("%w for pipeline %q: %w", ErrCheckpoint, p.definition.Name, err)
			} else {
				result.Snapshot = snapshot
			}
			return
		}
	}
	result.Status = starriver.PipelineStatusSuccess
	result.Data = p.assembleResult(dc)
	return
}
