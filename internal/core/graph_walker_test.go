package core

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

type mockExecutable struct {
	called chan struct{}
}

func (m *mockExecutable) ID() string { return "task1" }

func (m *mockExecutable) Execute(starriver.DataContext, any) starriver.Response {
	close(m.called)
	return helper.NewSuccessResponse()
}

type mockPipeline struct {
	status       starriver.PipelineStatus
	taskStatuses map[string]starriver.TaskStatus
	lock         sync.Mutex
}

func (p *mockPipeline) GetName() string { return "mock_pipeline" }
func (p *mockPipeline) GetTaskConfigure(taskId string) starriver.TaskConfigure {
	return starriver.TaskConfigure{}
}
func (p *mockPipeline) Run(dataContext starriver.DataContext) starriver.Result {
	return starriver.Result{}
}
func (p *mockPipeline) GetStatus() starriver.PipelineStatus { return p.status }
func (p *mockPipeline) GetTaskStatus(taskID string) starriver.TaskStatus {
	p.lock.Lock()
	defer p.lock.Unlock()
	return p.taskStatuses[taskID]
}
func (p *mockPipeline) SetTaskStatus(taskID string, state starriver.TaskStatus) bool {
	p.lock.Lock()
	defer p.lock.Unlock()
	p.taskStatuses[taskID] = state
	return true
}
func (p *mockPipeline) Env(key string) (interface{}, bool) { return nil, false }

func TestGraphWalker_Callback_ContextDone(t *testing.T) {
	p := &mockPipeline{}
	walker := &GraphWalker{Pipeline: p}
	ctx, cancel := context.WithCancel(context.Background())
	dc := NewDataContext(ctx, p, nil)
	defer dc.Release()
	cancel()
	exec := &mockExecutable{called: make(chan struct{})}
	resp := walker.callback(dc, exec)
	assert.False(t, resp.IsPass())
	assert.ErrorIs(t, resp.GetError(), context.Canceled)
	select {
	case <-exec.called:
		t.Fatal("started a cancelled task")
	default:
	}
}
