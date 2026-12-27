package dag

import (
	"errors"
	"fmt"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/util"
)

// Evaluate a conditional edge once, when its source becomes conclusive.
// A pending join keeps these decisions even if shared data later changes.
func (w *walkState) dependencies(dc *nodeDataContext, kind NodeType, edges []Edge, task *TaskState) (outcome, error) {
	var failures []string
	matched := 0
	waiting := false
	for _, edge := range edges {
		id := edge.Source().ID()
		state := w.Task(id).outcome()
		if state == pending {
			waiting = true
			continue
		}
		if state == skipped {
			continue
		}
		allow, err := task.matches(dc, edge)
		if err != nil {
			return failed, err
		}
		if !allow {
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
				w.handle(id)
			} else {
				w.deferred[id] = true
			}
		}
	}
	if eligible {
		return passed, nil
	}
	if waiting {
		return pending, nil
	}
	return skipped, nil
}

// A completed @any can cover newly failed alternatives. Historical failures
// already have a definitive Handled decision, even for v1 checkpoints.
func (w *walkState) handleNewFailures(dc starriver.DataContext, cfg starriver.TaskConfigure, edges []Edge) {
	for _, edge := range edges {
		id := edge.Source().ID()
		if !w.newFailures[id] {
			continue
		}
		node, cancel := newNodeDataContext(dc, cfg.Timeout)
		matched, err := evaluate(node, edge)
		cancel()
		if err != nil {
			task := w.Task(id)
			task.Err = errors.Join(task.Err, err)
			w.Set(id, task)
		} else if matched {
			w.handle(id)
		}
	}
}

func (task *TaskState) matches(dc *nodeDataContext, edge Edge) (bool, error) {
	if _, conditional := edge.(IsConditionalEdge); !conditional {
		return true, nil
	}
	id := edge.Source().ID()
	if allow, known := task.Matches[id]; known {
		return allow, nil
	}
	// v1 snapshots did not record the inputs of admitted tasks.
	if task.Status == starriver.TaskStatusBlocked {
		return true, nil
	}
	allow, err := evaluate(dc, edge)
	if err != nil {
		return false, err
	}
	if task.Matches == nil {
		task.Matches = make(map[string]bool)
	}
	task.Matches[id] = allow
	return allow, nil
}

func evaluate(dc *nodeDataContext, edge Edge) (bool, error) {
	condition, ok := edge.(IsConditionalEdge)
	if !ok {
		return true, nil
	}
	source := &nodeDataContext{RunContext: util.NewRunContext(dc.Context(), nil), parentData: dc.parentData, PrevTaskIDList: []string{edge.Source().ID()}, Properties: edge.Properties()}
	match, err := condition.Match(source)
	if dc.Err() != nil {
		err = dc.Err()
	}
	if err != nil {
		return false, fmt.Errorf("condition %s: %w", edge.ID(), err)
	}
	return match, nil
}
