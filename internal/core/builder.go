package core

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/dag"
	"github.com/thanksloving/starriver/registry"
)

func BuildPipeline(pc starriver.PipelineConf, status starriver.PipelineStatus, taskStatuses map[string]starriver.TaskStatus) (_ starriver.Pipeline, err error) {
	// Component factories are user code.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("build pipeline %q: %v", pc.Name, r)
		}
	}()
	limit := 10
	if pc.Concurrency != nil {
		limit = *pc.Concurrency
	}
	if limit <= 0 {
		return nil, fmt.Errorf("concurrency must be positive")
	}
	if pc.Timeout != nil && *pc.Timeout <= 0 {
		return nil, fmt.Errorf("pipeline timeout must be positive")
	}
	p := &pipeline{
		env:            pc.Env,
		Name:           pc.Name,
		status:         status,
		ResultKeys:     pc.Result,
		Timeout:        pc.Timeout,
		TaskStatuses:   make(map[string]starriver.TaskStatus),
		TaskConfigures: make(map[string]starriver.TaskConfigure),
	}
	nodes := make(map[string]dag.Vertex)
	graph := dag.Graph{}
	for _, task := range pc.Pipeline {
		id := task.ID
		if strings.TrimSpace(id) == "" || strings.TrimSpace(task.Name) == "" {
			return nil, fmt.Errorf("task id and name must be non-empty")
		}
		if _, ok := nodes[id]; ok {
			return nil, fmt.Errorf("duplicate task %q", id)
		}
		node, err := buildNode(&task)
		if err != nil {
			return nil, fmt.Errorf("task %q: %w", id, err)
		}
		nodes[id] = graph.Add(node)
		p.TaskConfigures[id] = task.Config
		p.TaskStatuses[id] = starriver.TaskStatusInit
	}
	for id, state := range taskStatuses {
		if nodes[id] == nil {
			return nil, fmt.Errorf("snapshot contains unknown task %q", id)
		}
		switch state {
		case starriver.TaskStatusInit, starriver.TaskStatusBlocked, starriver.TaskStatusSuccess, starriver.TaskStatusSkipped, starriver.TaskStatusFailure:
			p.TaskStatuses[id] = state
		default:
			return nil, fmt.Errorf("task %q: invalid state %q", id, state)
		}
	}
	for _, task := range pc.Pipeline {
		seen := make(map[string]bool)
		for _, dep := range task.Depends {
			if nodes[dep.ID] == nil {
				return nil, fmt.Errorf("task %q: missing dependency %q", task.ID, dep.ID)
			}
			if seen[dep.ID] {
				return nil, fmt.Errorf("task %q: duplicate dependency %q", task.ID, dep.ID)
			}
			seen[dep.ID] = true
			edge, err := buildEdge(nodes[dep.ID], nodes[task.ID], dep)
			if err != nil {
				return nil, fmt.Errorf("dependency %q -> %q: %w", dep.ID, task.ID, err)
			}
			graph.Connect(edge)
		}
	}
	p.Graph = dag.NewDAG(graph, dag.WithConcurrency(limit))
	if err := p.Graph.Validate(); err != nil {
		return nil, err
	}
	p.walker = GraphWalker{Pipeline: p}
	return p, nil
}

func buildNode(task *starriver.Task) (starriver.Node, error) {
	var node starriver.Node
	if strings.HasPrefix(task.Name, starriver.BuiltinNodePrefix) {
		node = registry.NewBuiltinNode(task.ID, task.Name)
		if n, ok := node.(dag.Node); ok && n.GetType() == dag.NodeTypeNot && len(task.Depends) != 1 {
			return nil, fmt.Errorf("@not requires exactly one dependency")
		}
	} else if component := registry.GetComponent(task.Name, task.Namespace); component != nil && component.Executor != nil {
		node = component.Executor(task.ID)
		if task.Config.Timeout == nil {
			task.Config.Timeout = component.Timeout
		}
	}
	if node == nil {
		return nil, fmt.Errorf("unknown component %q", task.Name)
	}
	if node.ID() != task.ID {
		return nil, fmt.Errorf("executor has id %q", node.ID())
	}
	if task.Config.Timeout != nil && *task.Config.Timeout <= 0 {
		return nil, fmt.Errorf("timeout must be positive")
	}
	return node, nil
}

func buildEdge(source, target dag.Vertex, dep starriver.Depend) (dag.Edge, error) {
	c := dep.Condition
	if c == nil {
		return dag.PropertyEdge(source, target, dep.Properties), nil
	}
	if c.Key == "" {
		return nil, fmt.Errorf("empty condition key")
	}
	switch c.Operator {
	case starriver.ConditionEQ, starriver.ConditionNE, starriver.ConditionGT, starriver.ConditionLT, starriver.ConditionGE, starriver.ConditionLE:
	case starriver.ConditionIn:
		if reflect.ValueOf(c.Value).Kind() != reflect.Slice {
			return nil, fmt.Errorf("in requires a list")
		}
	default:
		return nil, fmt.Errorf("invalid operator %q", c.Operator)
	}
	return dag.ConditionEdge(source, target, c.Key, c.Value, c.Operator).WithProperties(dep.Properties), nil
}
