package dag

import (
	"maps"
	"sync"

	"github.com/thanksloving/starriver"
)

// TaskState records a decision, including whether downstream work may run.
// Status alone is ambiguous for skipped tasks and for failures with always_pass.
type TaskState struct {
	Status  starriver.TaskStatus
	Pass    bool
	Level   starriver.FailureLevel
	Handled bool
	Err     error `json:"-"`
}

// Execution belongs to one pipeline run. Only the scheduler writes during a
// walk. Components may concurrently inspect progress through Pipeline.
type Execution struct {
	mu    sync.RWMutex
	tasks map[string]TaskState
}

func NewExecution(tasks map[string]TaskState) *Execution {
	return &Execution{tasks: tasks}
}

func (e *Execution) Task(id string) TaskState {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.tasks[id]
}

func (e *Execution) Set(id string, t TaskState) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.tasks[id] = t
}

func (e *Execution) Snapshot() map[string]TaskState {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return maps.Clone(e.tasks)
}

// Result is an engine-owned copy of a component response. No plugin method
// is called after the result leaves the protected worker.
type Result struct {
	TaskState
	Data map[string]any
}
