package core

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/builtin"
	"github.com/thanksloving/starriver/internal/dag"
	"github.com/thanksloving/starriver/internal/observe"
)

// Progress pairs scheduler decisions and store data. While a container is
// running its children commit separately, keyed by task ID and iteration.
// Once it finishes its regular result replaces the whole subtree.
type Progress struct {
	State    map[string]starriver.TaskStatus `json:"state"`
	Snapshot json.RawMessage                 `json:"snapshot"`
	Running  bool                            `json:"running"`
	Input    string                          `json:"input,omitempty"`
	Children Children                        `json:"children,omitempty"`
	Loops    map[string]string               `json:"loops,omitempty"`
}

type Children map[string]map[int]*Progress

type Journal struct {
	ID     string
	Resume *Progress
	Log    *observe.Log
	Save   func(Progress, bool) error
}

type journalKey struct{}

// Each scheduler snapshots its own pipeline. One writer serializes the
// resulting immutable snapshots into a consistent revision of the run.
type writer struct {
	mu     sync.Mutex
	root   *Progress
	save   func(Progress, bool) error
	stop   func()
	err    error
	closed bool
}

type scope struct {
	writer   *writer
	progress *Progress
	parent   *Progress
	task     string
	index    int
}

// RunDurable verifies the last root checkpoint before starting a session.
// The caller owns finalization and must preserve the old record on I/O error.
func RunDurable(ctx context.Context, conf starriver.PipelineConf, initial map[string]any, journal Journal, opts ...ContextOption) (starriver.Result, error) {
	p, err := newCompiler().build(conf, nil)
	if err != nil {
		return starriver.Result{}, err
	}
	store := builtin.NewSharedDataStore()
	root := journal.Resume
	if root == nil {
		root = &Progress{}
	} else {
		if err := store.Unmarshal(root.Snapshot); err != nil {
			return starriver.Result{}, fmt.Errorf("%w: %w", ErrCheckpoint, err)
		}
		if err := p.restore(ctx, root.State, store, root.Running); err != nil {
			return starriver.Result{}, fmt.Errorf("%w: %w", ErrCheckpoint, err)
		}
	}
	opts = append(opts, SetSharedDataStore(store), SetRequestID(journal.ID))
	dc := NewDataContext(ctx, p, initial, opts...)
	p.log = journal.Log
	w := &writer{root: root, save: journal.Save, stop: dc.Stop}
	s := &scope{writer: w, progress: root}
	s.attach(dc, p)
	result := p.Run(dc)
	// Canceled components can finish after their parent. Close the journal
	// under the same lock before the caller replaces the final record.
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	return result, w.err
}

// TrackLoop binds the entire batch before any child starts. Checking only
// the indices a caller still supplies would miss truncation on restart.
func TrackLoop(dc starriver.DataContext, id string, items []any) error {
	s, _ := dc.Value(journalKey{}).(*scope)
	if s == nil {
		return nil
	}
	digest, err := itemDigest(items)
	if err != nil {
		return err
	}
	s.writer.mu.Lock()
	defer s.writer.mu.Unlock()
	if s.writer.closed || dc.Err() != nil {
		return context.Canceled
	}
	if s.progress.Loops == nil {
		s.progress.Loops = make(map[string]string)
	}
	if known, ok := s.progress.Loops[id]; ok && known != digest {
		return fmt.Errorf("%w: loop inputs changed for %q", ErrCheckpoint, id)
	}
	s.progress.Loops[id] = digest
	return nil
}

func childScope(ctx context.Context, req ChildRequest) (*scope, error) {
	parent, _ := ctx.Value(journalKey{}).(*scope)
	if parent == nil {
		return nil, nil
	}
	input, err := inputDigest(req.Input)
	if err != nil {
		return nil, fmt.Errorf("%w: child input: %w", ErrCheckpoint, err)
	}
	w := parent.writer
	w.mu.Lock()
	defer w.mu.Unlock()
	previous := parent.progress.Children[req.TaskID][req.Iteration]
	if previous == nil {
		previous = &Progress{Input: input}
	} else if !previous.Running || previous.Input != input {
		return nil, fmt.Errorf("%w: inconsistent progress for %q iteration %d", ErrCheckpoint, req.TaskID, req.Iteration)
	}
	return &scope{writer: w, progress: previous, parent: parent.progress, task: req.TaskID, index: req.Iteration}, nil
}

func (s *scope) attach(dc starriver.DataContext, p *pipeline) {
	if s == nil {
		return
	}
	dc.WithValue(journalKey{}, s)
	p.execution.Save = func(tasks map[string]dag.TaskState, committed bool) error {
		snapshot, err := p.checkpoint(dc, tasks, true)
		w := s.writer
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.closed || w.err != nil || dc.Err() != nil {
			return w.err
		}
		if err == nil {
			s.update(statuses(tasks), snapshot)
			err = w.save(*w.root, committed)
		}
		if err != nil {
			w.err = fmt.Errorf("%w: save progress for %q: %w", ErrCheckpoint, dc.GetRequestID(), err)
			w.stop()
		}
		return w.err
	}
}

func (s *scope) update(state map[string]starriver.TaskStatus, snapshot []byte) {
	p := s.progress
	p.State, p.Snapshot, p.Running = state, snapshot, true
	for task := range p.Loops {
		if state[task] != starriver.TaskStatusInit && state[task] != starriver.TaskStatusBlocked {
			delete(p.Loops, task)
		}
	}
	for task := range p.Children {
		if state[task] != starriver.TaskStatusInit && state[task] != starriver.TaskStatusBlocked {
			delete(p.Children, task)
		}
	}
	if s.parent != nil {
		if s.parent.Children == nil {
			s.parent.Children = make(Children)
		}
		if s.parent.Children[s.task] == nil {
			s.parent.Children[s.task] = make(map[int]*Progress)
		}
		s.parent.Children[s.task][s.index] = p
	}
}

func statuses(tasks map[string]dag.TaskState) map[string]starriver.TaskStatus {
	state := make(map[string]starriver.TaskStatus, len(tasks))
	for id, task := range tasks {
		state[id] = task.Status
	}
	return state
}
