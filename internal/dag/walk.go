package dag

import (
	"errors"
	"slices"
	"sort"
	"time"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/observe"
)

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
	sort.Slice(edges, func(i, j int) bool {
		a, b := edges[i], edges[j]
		if a.Source().ID() == b.Source().ID() {
			return a.Target().ID() < b.Target().ID()
		}
		return a.Source().ID() < b.Source().ID()
	})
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
	queue := newDispatcher(limit, callback)
	w := walkState{
		Execution: run, span: observe.FromContext(dc.Context()),
		deferred: make(map[string]bool), newFailures: make(map[string]bool),
	}
	if run.Recovering {
		for id, task := range run.Snapshot() {
			if task.outcome() == failed && !task.Handled {
				w.newFailures[id] = true
			}
		}
	}
	w.save(dc, false)
	finish := func(id string) {
		for _, next := range outgoing[id] {
			remaining[next.ID()]--
			if remaining[next.ID()] == 0 {
				ready = append(ready, next)
			}
		}
	}
	for {
		for queue.active < limit && len(ready) > 0 && dc.Err() == nil {
			vertex := ready[0]
			ready = ready[1:]
			id := vertex.ID()
			pendingBefore := run.Save != nil && run.Task(id).outcome() == pending
			task, readyToRun := w.prepareNode(dc, vertex, incoming[id])
			if readyToRun {
				// Freeze conditional admission before the worker can change
				// shared data or exit the process.
				if run.Save != nil {
					saved := run.Task(id)
					if len(saved.Matches) > 0 {
						w.save(dc, false)
					}
					if saved.RetryAt != nil {
						if remaining := time.Until(*saved.RetryAt); remaining > 0 {
							queue.wait(task, remaining)
							continue
						}
					}
				}
				queue.start(task)
			} else {
				if pendingBefore {
					w.save(dc, false)
				}
				finish(id)
			}
		}
		if queue.active+queue.waiting == 0 {
			break
		}
		result := queue.next()
		task, resp := result.task, result.response
		id := task.vertex.ID()
		if resp.Retryable && task.policy != nil && task.retries < task.policy.MaxRetries {
			err := task.node.Err()
			if err == nil {
				retryAt := queue.retry(task, resp.Err)
				if run.Save != nil {
					// A restart repeats the in-flight attempt but never refills
					// retries already consumed by an earlier failure.
					saved := run.Task(id)
					saved.Retries = task.retries + 1
					saved.RetryAt = &retryAt
					run.Set(id, saved)
					w.save(dc, true)
				}
				continue
			}
			resp = Failure(err)
		}
		task.cancel()
		wasBlocked := run.Task(id).Status == starriver.TaskStatusBlocked
		if resp.Status == starriver.TaskStatusBlocked {
			resp.Retries = task.retries
		}
		final := w.complete(dc, id, resp)
		if len(resp.Data) > 0 || wasBlocked {
			dc.SetCurrentNodeData(id, resp.Data)
		}
		final.recordFinish(task.span)
		w.save(dc, true)
		finish(id)
	}
	return w.failures()
}

// Only deferred failures and the set of newly failed tasks are local to a
// walk. Decisions that must survive a checkpoint live in Execution.
type walkState struct {
	*Execution
	span                  *observe.Span
	deferred, newFailures map[string]bool
}

func (w *walkState) save(dc starriver.DataContext, committed bool) {
	if w.Save == nil || w.SaveError != nil || dc.Err() != nil {
		return
	}
	if err := w.Save(w.Snapshot(), committed); err != nil {
		w.SaveError = err
		dc.Stop()
	}
}

func (w *walkState) complete(dc starriver.DataContext, id string, result Result) TaskState {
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
	return task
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

// Only a newly decided task emits events. Completed tasks restored from
// a checkpoint and joins still waiting for a parent do not run again.
func (w *walkState) prepareNode(dc starriver.DataContext, v Vertex, edges []Edge) (dispatch, bool) {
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
		return dispatch{}, false
	}
	// Report slow condition reads while they are in progress. A blocked
	// predecessor can still defer this task, so wait for the decision in
	// that case and retain the original timestamp.
	node, cancel := newNodeDataContext(dc, cfg.Timeout)
	var span *observe.Span
	var started time.Time
	if w.span != nil {
		started = time.Now()
		if !slices.ContainsFunc(edges, func(edge Edge) bool {
			return w.Task(edge.Source().ID()).outcome() == pending
		}) {
			span = w.span.StartTask(node, id, saved.Status, started)
		}
	}
	state, err := w.dependencies(node, kind, edges, &saved)
	if err == nil && state == pending {
		cancel()
		w.Set(id, saved)
		return dispatch{}, false
	}
	if w.span != nil && span == nil {
		span = w.span.StartTask(node, id, saved.Status, started)
	}
	if err == nil && state == passed && !cfg.SkipExecution {
		w.Set(id, saved)
		return dispatch{vertex: v, node: node, cancel: cancel, retries: saved.Retries, policy: cfg.Retry, span: span}, true
	}
	cancel()
	if err != nil {
		saved = w.complete(dc, id, Failure(err))
	} else {
		saved = TaskState{Status: starriver.TaskStatusSkipped, Pass: state == passed}
		w.Set(id, saved)
	}
	saved.recordFinish(span)
	return dispatch{}, false
}
