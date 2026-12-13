package dag

import (
	"context"
	"sort"

	"github.com/thanksloving/starriver"
)

// Only the scheduler updates dependency counts and outcomes. Workers receive
// a fully prepared node context and send back one result.
type taskResult struct {
	id       string
	response starriver.Response
}

type outcome uint8

const (
	skipped outcome = iota
	passed
	failed  // only an executed failure can activate @not
	pending // a blocked ancestor must be resumed before this branch can run
)

func (g *acyclicGraph) Walk(dc starriver.DataContext, callback WalkFunc) starriver.Responses {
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
	responses := make(starriver.Responses)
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
			node, cancel, state := prepareNode(dc, v, incoming[id], states, handled)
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
		status := resp.GetStatus()
		wasBlocked := dc.Pipeline().GetTaskStatus(id) == starriver.TaskStatusBlocked
		dc.Pipeline().SetTaskStatus(id, status)
		if data := resp.GetData(); len(data) > 0 || wasBlocked {
			dc.SetCurrentNodeData(id, data)
		}
		responses[id] = resp
		switch {
		case status == starriver.TaskStatusBlocked:
			finish(id, pending)
		case resp.IsPass():
			finish(id, passed)
		default:
			if resp.GetFailureLevel() == starriver.FailureLevelFatal {
				dc.Stop()
			}
			finish(id, failed)
		}
	}
	for id := range handled {
		if resp := responses[id]; resp != nil && !resp.IsPass() && resp.GetFailureLevel() != starriver.FailureLevelFatal {
			delete(responses, id)
		}
	}
	return responses
}

// A nil node means the scheduler can propagate the outcome immediately.
func prepareNode(dc starriver.DataContext, v Vertex, edges []Edge, states map[string]outcome, handled map[string]bool) (*nodeDataContext, context.CancelFunc, outcome) {
	id := v.ID()
	tc := dc.Pipeline().GetTaskConfigure(id)
	saved := dc.Pipeline().GetTaskStatus(id)
	// Do not re-evaluate historical conditions after the shared data changes.
	switch saved {
	case starriver.TaskStatusSuccess:
		if _, builtin := v.(Node); builtin {
			for _, edge := range edges {
				handled[edge.Source().ID()] = true
			}
		}
		return nil, nil, passed
	case starriver.TaskStatusFailure:
		if tc.AlwaysPass {
			return nil, nil, passed
		}
		return nil, nil, failed
	case starriver.TaskStatusSkipped:
		if tc.SkipExecution {
			return nil, nil, passed
		}
		return nil, nil, skipped
	}
	node, cancel := newNodeDataContext(dc, tc.Timeout)
	state := dependencies(node, v, edges, states, handled, saved == starriver.TaskStatusBlocked)
	if state == passed && !tc.SkipExecution {
		return node, cancel, state
	}
	cancel()
	if state != pending {
		dc.Pipeline().SetTaskStatus(id, starriver.TaskStatusSkipped)
	}
	return nil, nil, state
}

// Test each condition against its own edge, before merging inputs. A skipped
// branch is neither a success nor a failure. Explicit skip_execution passes.
func dependencies(dc *nodeDataContext, v Vertex, edges []Edge, states map[string]outcome, handled map[string]bool, resuming bool) outcome {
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
		if condition, ok := edge.(IsConditionalEdge); ok && !resuming {
			source := &nodeDataContext{ctx: dc.ctx, DataContext: dc.DataContext, PrevTaskIDList: []string{id}, Properties: edge.Properties()}
			if !condition.Match(source) {
				continue
			}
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
			handled[id] = true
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
