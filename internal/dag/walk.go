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
	deferred := make(map[string]bool)
	states := make(map[string]outcome)
	handled := make(map[string]bool)
	finish := func(id string, state outcome) {
		states[id] = state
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
			node, cancel, state := prepareNode(dc, v, incoming[id], states, run, handled, deferred)
			if node == nil {
				finish(id, state)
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
		run.Set(id, resp.TaskState)
		if len(resp.Data) > 0 || wasBlocked {
			dc.SetCurrentNodeData(id, resp.Data)
		}
		switch {
		case resp.Status == starriver.TaskStatusBlocked:
			finish(id, pending)
		case resp.Pass:
			finish(id, passed)
		default:
			if resp.Level == starriver.FailureLevelFatal {
				dc.Stop()
			}
			finish(id, failed)
		}
	}
	// Waiting on an alternative is temporary. Keep its error until the
	// alternative actually succeeds, even across multiple checkpoints.
	failures := make(map[string]error)
	for id, task := range run.Snapshot() {
		if task.Pass || task.Level <= starriver.FailureLevelWarning {
			continue
		}
		if task.Level != starriver.FailureLevelFatal {
			if handled[id] {
				task.Handled = true
				run.Set(id, task)
			}
			if task.Handled || deferred[id] {
				continue
			}
		}
		if task.Err == nil {
			task.Err = errors.New("failed without an error")
		}
		failures[id] = task.Err
	}
	return failures
}

// A nil node means the scheduler can propagate the outcome immediately.
func prepareNode(dc starriver.DataContext, v Vertex, edges []Edge, states map[string]outcome, run *Execution, handled, deferred map[string]bool) (*nodeDataContext, context.CancelFunc, outcome) {
	id := v.ID()
	tc := dc.Pipeline().GetTaskConfigure(id)
	saved := run.Task(id)
	switch saved.Status {
	case starriver.TaskStatusSuccess, starriver.TaskStatusSkipped, starriver.TaskStatusFailure:
		if saved.Pass {
			// An @any can already have succeeded while another branch was blocked.
			if n, ok := v.(Node); ok && n.GetType() == NodeTypeAny {
				for _, edge := range edges {
					source := edge.Source().ID()
					if states[source] == failed && matches(dc, edge) {
						handled[source] = true
					}
				}
			}
			return nil, nil, passed
		}
		if saved.Status == starriver.TaskStatusFailure {
			return nil, nil, failed
		}
		return nil, nil, skipped
	}
	node, cancel := newNodeDataContext(dc, tc.Timeout)
	state := dependencies(node, v, edges, states, handled, deferred, saved.Status == starriver.TaskStatusBlocked)
	if state == passed && !tc.SkipExecution {
		return node, cancel, state
	}
	cancel()
	if state != pending {
		run.Set(id, TaskState{Status: starriver.TaskStatusSkipped, Pass: state == passed})
	}
	return nil, nil, state
}

// Test each condition against its own edge, before merging inputs. A skipped
// branch is neither a success nor a failure. Explicit skip_execution passes.
func dependencies(dc *nodeDataContext, v Vertex, edges []Edge, states map[string]outcome, handled, deferred map[string]bool, resuming bool) outcome {
	var kind NodeType
	if n, ok := v.(Node); ok {
		kind = n.GetType()
	}
	var failures []string
	matched := 0
	waiting := false
	for _, edge := range edges {
		id := edge.Source().ID()
		state := states[id]
		if state == pending {
			waiting = true
			continue
		}
		if !resuming && !matches(dc, edge) {
			continue
		}
		if state == failed {
			failures = append(failures, id)
		}
		if state != passed && !(kind == NodeTypeNot && state == failed) {
			continue
		}
		matched++
		dc.AppendPrevTask(id)
		dc.AppendProperties(edge.Properties())
	}
	eligible := false
	switch kind {
	case NodeTypeAny:
		eligible = matched > 0 || len(edges) == 0
	case NodeTypeNot:
		eligible = len(failures) == 1
	default:
		eligible = matched == len(edges)
	}
	if (eligible || waiting) && (kind == NodeTypeNot || kind == NodeTypeAny) {
		for _, id := range failures {
			if eligible {
				handled[id] = true
			} else {
				deferred[id] = true
			}
		}
	}
	if eligible {
		return passed
	}
	if waiting {
		return pending
	}
	return skipped
}

func matches(dc starriver.DataContext, edge Edge) bool {
	condition, ok := edge.(IsConditionalEdge)
	if !ok {
		return true
	}
	base := dc
	if node, ok := dc.(*nodeDataContext); ok {
		base = node.DataContext
	}
	source := &nodeDataContext{ctx: dc.Context(), DataContext: base, PrevTaskIDList: []string{edge.Source().ID()}, Properties: edge.Properties()}
	return condition.Match(source)
}
