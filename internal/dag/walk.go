package dag

import (
	"context"
	"errors"
	"sort"

	"github.com/thanksloving/starriver"
)

// Only the scheduler updates dependency counts and outcomes. Workers receive
// a fully prepared node context and send back one result.
type taskResult struct {
	id       string
	response Result
}

type outcome uint8

const (
	skipped outcome = iota
	passed
	failed  // only an executed failure can activate @not
	pending // a blocked ancestor must be resumed before this branch can run
)

func (g *acyclicGraph) Walk(dc starriver.DataContext, run *Execution, callback WalkFunc) map[string]error {
	incoming := make(map[string][]Edge)
	outgoing := make(map[string][]Vertex)
	remaining := make(map[string]int)
	edges := g.Edges()
	// Stable precedence for duplicate property/output names across dependencies.
	sort.Slice(edges, func(i, j int) bool { return edges[i].Source().ID() < edges[j].Source().ID() })
	for _, edge := range edges {
		from, to := edge.Source().ID(), edge.Target().ID()
		incoming[to] = append(incoming[to], edge)
		outgoing[from] = append(outgoing[from], edge.Target())
		remaining[to]++
	}
	var ready []Vertex
	for _, v := range g.Vertices() {
		if remaining[v.ID()] == 0 {
			ready = append(ready, v)
		}
	}
	limit := g.concurrency
	if limit <= 0 || limit > len(g.vertices) {
		limit = len(g.vertices)
	}
	completed := make(chan taskResult, limit)
	w := walkState{Execution: run, deferred: make(map[string]bool), newFailures: make(map[string]bool)}
	finish := func(id string) {
		for _, next := range outgoing[id] {
			remaining[next.ID()]--
			if remaining[next.ID()] == 0 {
				ready = append(ready, next)
			}
		}
	}
	active := 0
	for len(ready) > 0 || active > 0 {
		for active < limit && len(ready) > 0 && dc.Err() == nil {
			v := ready[0]
			ready = ready[1:]
			id := v.ID()
			node, cancel := w.prepareNode(dc, v, incoming[id])
			if node == nil {
				finish(id)
				continue
			}
			active++
			go func(vertex Vertex) {
				defer cancel()
				completed <- taskResult{vertex.ID(), callback(node, vertex)}
			}(v)
		}
		if active == 0 {
			break
		}
		result := <-completed
		active--
		id, resp := result.id, result.response
		wasBlocked := run.Task(id).Status == starriver.TaskStatusBlocked
		w.complete(dc, id, resp)
		if len(resp.Data) > 0 || wasBlocked {
			dc.SetCurrentNodeData(id, resp.Data)
		}
		finish(id)
	}
	return w.failures()
}

// Only deferred failures and the set of newly failed tasks are local to a
// walk. Decisions that must survive a checkpoint live in Execution.
type walkState struct {
	*Execution
	deferred, newFailures map[string]bool
}

func (w *walkState) complete(dc starriver.DataContext, id string, result Result) {
	task := result.TaskState
	if result.Infrastructure {
		task.Status, task.Pass, task.Level = starriver.TaskStatusFailure, false, starriver.FailureLevelFatal
	} else {
		task.applyPolicy(w.configs[id])
	}
	if task.Status == starriver.TaskStatusBlocked {
		task.Matches = w.Task(id).Matches
	}
	w.Set(id, task)
	if task.outcome() == failed {
		w.newFailures[id] = true
		if task.Level == starriver.FailureLevelFatal {
			dc.Stop()
		}
	}
}

func (w *walkState) failures() map[string]error {
	failures := make(map[string]error)
	for id, task := range w.Snapshot() {
		if task.Pass || task.Level <= starriver.FailureLevelWarning {
			continue
		}
		if task.Level != starriver.FailureLevelFatal && (task.Handled || w.deferred[id]) {
			continue
		}
		if task.Err == nil {
			task.Err = errors.New("failed without an error")
		}
		failures[id] = task.Err
	}
	return failures
}

func (w *walkState) handle(id string) {
	task := w.Task(id)
	task.Handled = true
	w.Set(id, task)
}

// A nil node means the scheduler can propagate the outcome immediately.
func (w *walkState) prepareNode(dc starriver.DataContext, v Vertex, edges []Edge) (*nodeDataContext, context.CancelFunc) {
	id := v.ID()
	cfg, saved := w.configs[id], w.Task(id)
	var kind NodeType
	if n, ok := v.(Node); ok {
		kind = n.GetType()
	}
	if saved.outcome() != pending {
		if saved.Pass && kind == NodeTypeAny {
			w.handleNewFailures(dc, cfg, edges)
		}
		return nil, nil
	}
	node, cancel := newNodeDataContext(dc, cfg.Timeout)
	state, err := w.dependencies(node, kind, edges, &saved)
	if err != nil {
		cancel()
		w.complete(dc, id, Failure(err))
		return nil, nil
	}
	if state == passed && !cfg.SkipExecution {
		w.Set(id, saved)
		return node, cancel
	}
	cancel()
	if state != pending {
		saved = TaskState{Status: starriver.TaskStatusSkipped, Pass: state == passed}
	}
	w.Set(id, saved)
	return nil, nil
}
