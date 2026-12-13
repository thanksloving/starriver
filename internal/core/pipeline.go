package core

import (
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/dag"
)

var (
	_ starriver.Pipeline = (*pipeline)(nil)
)

type (
	pipeline struct {
		Name           string
		env            map[string]interface{}
		status         starriver.PipelineStatus
		walker         GraphWalker
		TaskConfigures map[string]starriver.TaskConfigure
		lock           sync.RWMutex
		running        bool
		TaskStatuses   map[string]starriver.TaskStatus
		ResultKeys     []string
		Timeout        *time.Duration
		Graph          dag.DAG
	}
)

func (p *pipeline) GetName() string {
	return p.Name
}

func (p *pipeline) GetTaskConfigure(taskId string) starriver.TaskConfigure {
	if config, ok := p.TaskConfigures[taskId]; ok {
		return config
	}
	return starriver.TaskConfigure{}
}

func (p *pipeline) GetStatus() starriver.PipelineStatus {
	p.lock.RLock()
	defer p.lock.RUnlock()
	return p.status
}

func (p *pipeline) Env(key string) (interface{}, bool) {
	if p.env == nil {
		return nil, false
	}
	val, ok := p.env[key]
	return val, ok
}

func (p *pipeline) GetTaskStatus(taskID string) starriver.TaskStatus {
	p.lock.RLock()
	defer p.lock.RUnlock()
	return p.TaskStatuses[taskID]
}

func (p *pipeline) SetTaskStatus(taskID string, state starriver.TaskStatus) bool {
	p.lock.Lock()
	defer p.lock.Unlock()
	switch p.TaskStatuses[taskID] {
	case starriver.TaskStatusSuccess, starriver.TaskStatusSkipped, starriver.TaskStatusFailure:
		return false
	case starriver.TaskStatusBlocked, starriver.TaskStatusInit:
		p.TaskStatuses[taskID] = state
	default:
		return false
	}
	return true
}

func (p *pipeline) assembleResult(dataContext starriver.DataContext) map[string]interface{} {
	if len(p.ResultKeys) == 0 {
		return nil
	}
	data := make(map[string]interface{})
	leaves, _ := p.Graph.Leaves()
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
	for _, key := range p.ResultKeys {
		if val, ok := getResultFunc(key); ok {
			data[key] = val
		} else {
			dataContext.Errorf("[pipeline]%q result key %q not exist", p.Name, key)
		}
	}
	return data
}

func (p *pipeline) Run(dc starriver.DataContext) (result starriver.Result) {
	p.lock.Lock()
	if p.running || p.status != starriver.PipelineStatusInit && p.status != starriver.PipelineStatusBlocked {
		p.lock.Unlock()
		return starriver.Result{Status: starriver.PipelineStatusFailure, Error: fmt.Errorf("pipeline %q already started", p.Name)}
	}
	p.running = true
	p.lock.Unlock()
	defer dc.Release()
	defer func() {
		p.lock.Lock()
		defer p.lock.Unlock()
		p.status = result.Status
		p.running = false
	}()
	if p.Timeout != nil {
		cancel := dc.WithTimeout(*p.Timeout)
		defer cancel()
	}
	result.Error = p.walker.Walk(p.Graph, dc)
	p.lock.RLock()
	result.State = maps.Clone(p.TaskStatuses)
	p.lock.RUnlock()
	if result.Error != nil {
		result.Status = starriver.PipelineStatusFailure
		return
	}
	for _, state := range result.State {
		if state == starriver.TaskStatusBlocked {
			result.Status = starriver.PipelineStatusBlocked
			snapshot, err := dc.Marshal()
			if err != nil {
				result.Status = starriver.PipelineStatusFailure
				result.Error = fmt.Errorf("snapshot pipeline %q: %w", p.Name, err)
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
