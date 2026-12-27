package dag

import (
	"maps"
	"sync"
	"time"

	"github.com/thanksloving/starriver"
)

// TaskState records a decision, including whether downstream work may run.
// Status alone is ambiguous for skipped tasks and for failures with always_pass.
type TaskState struct {
	Status  starriver.TaskStatus
	Pass    bool
	Level   starriver.FailureLevel
	Handled bool
	Retries int             `json:",omitempty"`
	RetryAt *time.Time      `json:",omitempty"`
	Matches map[string]bool `json:",omitempty"`
	Err     error           `json:"-"`
}

// Execution belongs to one pipeline run. Only the scheduler writes during a
// walk. Components may concurrently inspect progress through Pipeline.
type Execution struct {
	// Optional synchronous persistence barrier, owned by the scheduler.
	Save       func(map[string]TaskState, bool) error
	SaveError  error
	Recovering bool
	mu         sync.RWMutex
	tasks      map[string]TaskState
	configs    map[string]starriver.TaskConfigure
}

func NewExecution(tasks map[string]TaskState, configs map[string]starriver.TaskConfigure) *Execution {
	return &Execution{tasks: tasks, configs: configs}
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
	Infrastructure bool
	Retryable      bool
	Data           map[string]any
}

func Failure(err error) Result {
	return Result{TaskState: TaskState{Status: starriver.TaskStatusFailure, Level: starriver.FailureLevelError, Err: err}}
}

// Live and restored tasks follow the same routing rules.
func (t TaskState) outcome() outcome {
	switch {
	case t.Status == starriver.TaskStatusBlocked || t.Status == starriver.TaskStatusInit:
		return pending
	case t.Pass:
		return passed
	case t.Status == starriver.TaskStatusFailure:
		return failed
	default:
		return skipped
	}
}

func (t *TaskState) applyPolicy(cfg starriver.TaskConfigure) {
	if t.Status == starriver.TaskStatusBlocked {
		t.Pass = false
		return
	}
	if cfg.AlwaysPass {
		t.Pass = true
	} else if cfg.AbortIfError && t.Level > starriver.FailureLevelWarning {
		t.Level = starriver.FailureLevelFatal
	}
}
