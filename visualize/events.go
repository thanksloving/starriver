package visualize

import (
	"fmt"

	"github.com/thanksloving/starriver"
)

// Resolve by span ID, not by task or pipeline name. Concurrent iterations
// of a Loop can use identical names and finish in any order.
type span struct {
	graph   *graph
	node    *node
	attempt *attempt
}

func (s span) interrupt() {
	switch {
	case s.attempt != nil:
		s.attempt.Status = "interrupted"
	case s.node != nil:
		s.node.Status = "interrupted"
	case s.graph != nil:
		s.graph.Status = "interrupted"
	}
}

func (n *node) child(e starriver.Event) (*graph, error) {
	if n.byIteration == nil {
		n.byIteration = make(map[int]*graph)
	}
	if g := n.byIteration[e.Iteration]; g != nil {
		return g, nil
	}
	g, err := newGraph(e.Pipeline, e.Topology)
	if err != nil {
		return nil, err
	}
	g.Iteration = e.Iteration
	n.byIteration[e.Iteration] = g
	n.Children = append(n.Children, g)
	return g, nil
}

func build(conf starriver.PipelineConf, events []starriver.Event) (*graph, error) {
	if len(events) == 0 {
		return plan(conf, 0)
	}
	var root *graph
	if len(conf.Pipeline) > 0 {
		g, err := newGraph(conf.Name, starriver.Describe(conf.Pipeline))
		if err != nil {
			return nil, err
		}
		root = g
	}
	active := make(map[string]span)
	var traceID string
	for _, e := range events {
		if e.SpanID == "" {
			return nil, fmt.Errorf("missing span ID for %s", e.Kind)
		}
		if traceID == "" {
			traceID = e.TraceID
		}
		if e.TraceID != traceID {
			return nil, fmt.Errorf("cannot mix different workflow traces")
		}
		parent, current := active[e.ParentSpanID], active[e.SpanID]
		switch e.Kind {
		case starriver.EventPipelineStarted:
			var g *graph
			var err error
			if e.ParentSpanID == "" {
				// A crashed process leaves open spans. A subsequent root
				// starts a new session, retaining earlier completed tasks.
				for _, s := range active {
					s.interrupt()
				}
				clear(active)
				if root == nil {
					root, err = newGraph(e.Pipeline, e.Topology)
				}
				g = root
			} else if parent.node != nil {
				g, err = parent.node.child(e)
			} else {
				return nil, fmt.Errorf("missing parent task for pipeline %q", e.Pipeline)
			}
			if err != nil {
				return nil, err
			}
			if g.Name != e.Pipeline || !g.matches(e.Topology) {
				return nil, fmt.Errorf("definition does not match trace of %q", e.Pipeline)
			}
			g.Status = "running"
			g.Sessions++
			active[e.SpanID] = span{graph: g}
		case starriver.EventTaskStarted:
			if parent.graph == nil {
				return nil, fmt.Errorf("missing pipeline for task %q", e.TaskID)
			}
			n := parent.graph.byID[e.TaskID]
			if n == nil || n.Component != e.Component {
				return nil, fmt.Errorf("task %q does not match graph", e.TaskID)
			}
			n.Status = "running"
			active[e.SpanID] = span{node: n}
		case starriver.EventAttemptStarted:
			if parent.node == nil {
				return nil, fmt.Errorf("missing task for attempt %d", e.Attempt)
			}
			a := &attempt{Number: e.Attempt, Status: "running"}
			parent.node.Attempts = append(parent.node.Attempts, a)
			active[e.SpanID] = span{node: parent.node, attempt: a}
		case starriver.EventRetryScheduled:
			if current.node == nil {
				return nil, fmt.Errorf("missing task for retry")
			}
			n := current.node
			n.Retries++
			if len(n.Attempts) > 0 {
				n.Attempts[len(n.Attempts)-1].RetryDelay = e.RetryDelay
			}
		case starriver.EventAttemptFinished:
			if current.attempt == nil {
				return nil, fmt.Errorf("missing start of attempt")
			}
			current.attempt.Status, current.attempt.Duration = string(e.TaskStatus), e.Duration
			delete(active, e.SpanID)
		case starriver.EventTaskFinished:
			if current.node == nil {
				return nil, fmt.Errorf("missing start of task %q", e.TaskID)
			}
			current.node.Status = string(e.TaskStatus)
			current.node.Duration += e.Duration
			delete(active, e.SpanID)
		case starriver.EventPipelineFinished:
			if current.graph == nil {
				return nil, fmt.Errorf("missing start of pipeline %q", e.Pipeline)
			}
			current.graph.Status = string(e.PipelineStatus)
			current.graph.Duration += e.Duration
			delete(active, e.SpanID)
		}
	}
	if root == nil {
		return nil, fmt.Errorf("no root pipeline in trace")
	}
	return root, nil
}
