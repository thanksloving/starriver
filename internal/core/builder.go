package core

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/dag"
	"github.com/thanksloving/starriver/internal/definition"
	"github.com/thanksloving/starriver/internal/util"
	"github.com/thanksloving/starriver/registry"
)

// ChildRunner identifies container nodes. The named parameter holds their
// child definition and may be provided either statically or at run time.
type ChildRunner interface {
	ChildPipelineParameter() string
}

// A compiler pins the factory catalog and inherited settings for one graph.
// Static and runtime child definitions must use the same compilation rules.
type compiler struct {
	catalog registry.Catalog
	depth   int
	retry   *starriver.RetryPolicy
}

func newCompiler() compiler { return compiler{catalog: registry.Snapshot()} }

func (c compiler) child(retry *starriver.RetryPolicy) compiler {
	return compiler{catalog: c.catalog, depth: c.depth + 1, retry: retry}
}

// A plan holds topology and validated bindings only. Each iteration gets
// its own executors and execution state, even when it reuses a static plan.
type plan struct {
	definition starriver.PipelineConf
	source     compiler
	limit      int
	graph      schedule
	configs    map[string]starriver.TaskConfigure
	factories  map[string]registry.ExecutableFunc
	children   map[string]childPlan
}

// A container supplies defaults to its children. Retrying the container
// itself would repeat already completed tasks and loop iterations.
type childPlan struct {
	compiled *plan // nil for definitions supplied at runtime
	source   compiler
}

type schedule interface {
	Leaves() ([]dag.Vertex, error)
	Walk(starriver.DataContext, *dag.Execution, dag.WalkFunc) map[string]error
}

type taskID string

func (id taskID) ID() string { return string(id) }

func BuildPipeline(pc starriver.PipelineConf) (starriver.Pipeline, error) {
	p, err := newCompiler().build(pc, nil)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (c compiler) build(pc starriver.PipelineConf, parent *budget) (*pipeline, error) {
	executors := make(map[string]starriver.Executable)
	compiled, err := c.compile(util.CloneConfig(pc), executors)
	if err != nil {
		return nil, err
	}
	return compiled.start(parent, executors)
}

func (p *plan) start(parent *budget, executors map[string]starriver.Executable) (_ *pipeline, err error) {
	defer recoverBuild(p.definition.Name, &err)
	if executors == nil {
		executors = make(map[string]starriver.Executable, len(p.factories))
		for id, factory := range p.factories {
			exec := factory(id)
			if exec == nil || exec.ID() != id {
				return nil, fmt.Errorf("invalid executor for task %q", id)
			}
			executors[id] = exec
		}
	}
	tasks := make(map[string]dag.TaskState, len(p.configs))
	for id := range p.configs {
		tasks[id] = dag.TaskState{Status: starriver.TaskStatusInit}
	}
	run := &pipeline{plan: p, status: starriver.PipelineStatusInit, execution: dag.NewExecution(tasks, p.configs)}
	run.walker = GraphWalker{configs: p.configs, executors: executors, budget: &budget{parent: parent, slots: make(chan struct{}, p.limit)}}
	// A timeout can return before Execute exits. Serialize attempts of this
	// executor even when the surrounding graph permits parallel work.
	for id, cfg := range p.configs {
		if r := cfg.Retry; r != nil && r.MaxRetries > 0 {
			if run.walker.attemptSlots == nil {
				run.walker.attemptSlots = make(map[string]*budget)
			}
			run.walker.attemptSlots[id] = &budget{parent: run.walker.budget, slots: make(chan struct{}, 1)}
		}
	}
	return run, nil
}

// Factories and ParameterNew are user code.
func recoverBuild(name string, err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("build pipeline %q: %v", name, r)
	}
}

func (c compiler) compile(pc starriver.PipelineConf, executors map[string]starriver.Executable) (_ *plan, err error) {
	defer recoverBuild(pc.Name, &err)
	if c.depth > definition.MaxChildDepth {
		return nil, fmt.Errorf("subpipeline nesting exceeds %d levels (possible recursive definition)", definition.MaxChildDepth)
	}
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
	p := &plan{
		definition: pc, source: c, limit: limit,
		configs:   make(map[string]starriver.TaskConfigure),
		factories: make(map[string]registry.ExecutableFunc),
		children:  make(map[string]childPlan),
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
		task.Config.Params = slices.Clone(task.Config.Params)
		node, err := p.buildNode(&task, executors)
		if err != nil {
			return nil, fmt.Errorf("task %q: %w", id, err)
		}
		nodes[id] = graph.Add(node)
		p.configs[id] = task.Config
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
	compiledGraph := dag.NewDAG(graph, dag.WithConcurrency(limit))
	if err := compiledGraph.Validate(); err != nil {
		return nil, err
	}
	p.graph = compiledGraph
	return p, nil
}

func (p *plan) buildNode(task *starriver.Task, executors map[string]starriver.Executable) (starriver.Node, error) {
	if err := validateRetry(task.Config.Retry); err != nil {
		return nil, err
	}
	var node starriver.Node
	if strings.HasPrefix(task.Name, starriver.BuiltinNodePrefix) {
		if task.Config.Retry != nil {
			return nil, fmt.Errorf("%s does not accept retry", task.Name)
		}
		node = registry.NewBuiltinNode(task.ID, task.Name)
		if len(task.Config.Params) != 0 {
			return nil, fmt.Errorf("%s does not accept parameters", task.Name)
		}
		if n, ok := node.(dag.Node); ok && n.GetType() == dag.NodeTypeNot && len(task.Depends) != 1 {
			return nil, fmt.Errorf("@not requires exactly one dependency")
		}
	} else if component := p.source.catalog.GetComponent(task.Name, task.Namespace); component != nil && component.Executor != nil {
		exec := component.Executor(task.ID)
		if exec == nil || exec.ID() != task.ID {
			return nil, fmt.Errorf("invalid executor for task %q", task.ID)
		}
		p.factories[task.ID] = component.Executor
		if executors != nil {
			executors[task.ID] = exec
		}
		node = taskID(task.ID)
		if task.Config.Retry == nil {
			task.Config.Retry = p.source.retry
		}
		if _, container := exec.(ChildRunner); container {
			p.children[task.ID] = childPlan{source: p.source.child(task.Config.Retry)}
			task.Config.Retry = nil
		}
		if err := p.validateParams(task, exec, component.Input); err != nil {
			return nil, err
		}
		if task.Config.Timeout == nil {
			task.Config.Timeout = component.Timeout
		}
	}
	if node == nil {
		return nil, fmt.Errorf("unknown component %q", task.Name)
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
