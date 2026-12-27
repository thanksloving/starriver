// Package visualize creates self-contained, offline workflow reports.
package visualize

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"time"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/definition"
)

// The model is a whitelist. Neither the source configuration nor entire
// events (which can include sensitive error messages) enter the document.
type graph struct {
	Name          string
	Status        string
	Duration      time.Duration
	Iteration     int
	Sessions      int
	Nodes         []*node
	Columns, Rows int
	byID          map[string]*node
}

type node struct {
	starriver.TaskInfo
	Column      int
	Row         float64
	Status      string
	Duration    time.Duration
	Retries     int
	Attempts    []*attempt
	Children    []*graph
	byIteration map[int]*graph
}

type attempt struct {
	Number     int
	Status     string
	Duration   time.Duration
	RetryDelay time.Duration
}

func newGraph(name string, topology *starriver.Topology) (*graph, error) {
	g := &graph{Name: name, Status: "pending", byID: make(map[string]*node)}
	if topology == nil {
		return g, nil
	}
	for _, info := range topology.Tasks {
		if info.ID == "" || g.byID[info.ID] != nil {
			return nil, fmt.Errorf("empty or duplicate task %q", info.ID)
		}
		n := &node{TaskInfo: info, Status: "pending"}
		g.byID[info.ID] = n
		g.Nodes = append(g.Nodes, n)
	}
	return g, nil
}

// A plan can be rendered without a component registry or running a factory.
func plan(conf starriver.PipelineConf, depth int) (*graph, error) {
	if depth > definition.MaxChildDepth {
		return nil, fmt.Errorf("subpipeline nesting exceeds %d levels", definition.MaxChildDepth)
	}
	g, err := newGraph(conf.Name, starriver.Describe(conf.Pipeline))
	if err != nil {
		return nil, err
	}
	for _, task := range conf.Pipeline {
		for _, p := range task.Config.Params {
			if !definition.IsChildParameter(task.Name, p.Name) || p.Type != starriver.ParamTypeLiteral {
				continue
			}
			child, ok := p.Literal.(starriver.PipelineConf)
			if !ok {
				data, err := json.Marshal(p.Literal)
				if err != nil {
					return nil, err
				}
				if err := json.Unmarshal(data, &child); err != nil {
					return nil, err
				}
			}
			nested, err := plan(child, depth+1)
			if err != nil {
				return nil, err
			}
			g.byID[task.ID].Children = []*graph{nested}
		}
	}
	return g, nil
}

func (g *graph) matches(topology *starriver.Topology) bool {
	if topology == nil {
		return true
	}
	if len(topology.Tasks) != len(g.Nodes) {
		return false
	}
	for _, info := range topology.Tasks {
		if n := g.byID[info.ID]; n == nil || !reflect.DeepEqual(n.TaskInfo, info) {
			return false
		}
	}
	return true
}

// Longest-path layers keep every edge forward, including joins and
// definitions whose tasks are not listed in execution order.
func (g *graph) layout() error {
	if len(g.Nodes) == 0 {
		return fmt.Errorf("no tasks in pipeline %q", g.Name)
	}
	next := make(map[string][]*node)
	left := make(map[string]int)
	var queue []*node
	for _, n := range g.Nodes {
		left[n.ID] = len(n.Depends)
		if len(n.Depends) == 0 {
			queue = append(queue, n)
		}
		for _, dep := range n.Depends {
			if g.byID[dep.ID] == nil {
				return fmt.Errorf("unknown dependency %q for %q", dep.ID, n.ID)
			}
			next[dep.ID] = append(next[dep.ID], n)
		}
	}
	for i := 0; i < len(queue); i++ {
		n := queue[i]
		for _, child := range next[n.ID] {
			child.Column = max(child.Column, n.Column+1)
			left[child.ID]--
			if left[child.ID] == 0 {
				queue = append(queue, child)
			}
		}
	}
	if len(queue) != len(g.Nodes) {
		return fmt.Errorf("cycle in pipeline %q", g.Name)
	}
	counts := make(map[int]int)
	for _, n := range g.Nodes {
		n.Row = float64(counts[n.Column])
		counts[n.Column]++
		g.Rows = max(g.Rows, counts[n.Column])
		g.Columns = max(g.Columns, n.Column+1)
	}
	for _, n := range g.Nodes {
		n.Row += float64(g.Rows-counts[n.Column]) / 2
		sort.SliceStable(n.Children, func(i, j int) bool { return n.Children[i].Iteration < n.Children[j].Iteration })
		for _, child := range n.Children {
			if err := child.layout(); err != nil {
				return err
			}
		}
	}
	return nil
}
