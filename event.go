package starriver

import (
	"context"
	"time"
)

// SpanStarter begins a pipeline, task or attempt span. Return a value-only child of ctx
// to propagate trace metadata to components, and an optional callback for
// retries and the final event. Starts may overlap across tasks. Keep both
// callbacks short. Errors may contain sensitive component data.
type SpanStarter func(ctx context.Context, start Event) (context.Context, func(Event, error))

// Observer receives a value snapshot of a workflow event. It should return
// promptly. Events are serialized within a run, including its children.
// A single observer may serve multiple independent runs concurrently.
type Observer func(Event)

// EventKind identifies a transition in a pipeline, task or attempt.
type EventKind string

const (
	EventPipelineStarted  EventKind = "pipeline.started"
	EventPipelineFinished EventKind = "pipeline.finished"
	EventTaskStarted      EventKind = "task.started"
	EventTaskFinished     EventKind = "task.finished"
	EventAttemptStarted   EventKind = "attempt.started"
	EventAttemptFinished  EventKind = "attempt.finished"
	// EventRetryScheduled identifies the failed attempt and the planned wait for the next one.
	EventRetryScheduled EventKind = "retry.scheduled"
)

// TraceContext identifies a span in the execution tree. ParentSpanID is
// empty for a root pipeline.
type TraceContext struct {
	TraceID      string `json:"trace_id"`
	SpanID       string `json:"span_id"`
	ParentSpanID string `json:"parent_span_id,omitempty"`
}

// Event contains execution metadata without task inputs, outputs or a live
// data context. Duration is the elapsed time of a finished span. Task
// durations include condition checks and backoff. Attempt durations include
// the wait for execution capacity. Error may contain component-supplied text.
type Event struct {
	TraceContext
	// Topology is a detached graph on pipeline.started only.
	Topology  *Topology     `json:"topology,omitempty"`
	Kind      EventKind     `json:"kind"`
	Time      time.Time     `json:"time"`
	Duration  time.Duration `json:"duration_ns,omitempty"`
	RequestID string        `json:"request_id"`
	Pipeline  string        `json:"pipeline"`
	TaskID    string        `json:"task_id,omitempty"`
	Component string        `json:"component,omitempty"`
	Attempt   int           `json:"attempt,omitempty"`
	// Iteration is one-based within an immediate Loop child. Zero means
	// the pipeline was not started by a Loop.
	Iteration      int            `json:"iteration,omitempty"`
	PipelineStatus PipelineStatus `json:"pipeline_status,omitempty"`
	TaskStatus     TaskStatus     `json:"task_status,omitempty"`
	// Pass applies to finished attempts and the final task routing decision.
	Pass       bool          `json:"pass,omitempty"`
	Error      string        `json:"error,omitempty"`
	RetryDelay time.Duration `json:"retry_delay_ns,omitempty"`
}
