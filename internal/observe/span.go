// Package observe records workflow transitions independently of scheduling.
package observe

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/thanksloving/starriver"
)

type observerKey struct{}
type spanKey struct{}

// A root run owns one sink. Delivery and the set of open spans are serialized
// across all its tasks and child workflows. Finished spans are unlinked.
type sink struct {
	mu         sync.Mutex
	observer   starriver.Observer
	delivering bool
	pending    []starriver.Event
	done       chan struct{}
}

func SetObserver(dc starriver.DataContext, observer starriver.Observer) {
	// An explicit override starts its own recording scope. Mask the
	// inherited span as well when the caller opts out with nil.
	if FromContext(dc.Context()) != nil {
		dc.WithValue(spanKey{}, (*Span)(nil))
	}
	dc.WithValue(observerKey{}, observer)
}

// Span keeps immutable start metadata and a link to its open descendants.
type Span struct {
	sink       *sink
	start      starriver.Event
	parent     *Span
	components map[string]string

	// Guarded by sink.mu.
	children    map[*Span]struct{}
	closed      bool
	lastAttempt int
}

func (s *Span) Bind(dc starriver.DataContext) {
	if s != nil {
		dc.WithValue(spanKey{}, s)
	}
}

func FromContext(ctx context.Context) *Span {
	span, _ := ctx.Value(spanKey{}).(*Span)
	return span
}

// TraceFromContext returns the current pipeline or attempt identity.
func TraceFromContext(ctx context.Context) (starriver.TraceContext, bool) {
	if span := FromContext(ctx); span != nil {
		return span.start.TraceContext, true
	}
	return starriver.TraceContext{}, false
}

// A failing recorder must not change task outcomes.
func (out *sink) notify(event starriver.Event) {
	defer func() { _ = recover() }()
	out.observer(event)
}

// unlockAndDeliver releases the state lock before calling user code. If
// an observer starts another workflow on this trace, that run queues its
// events for the current caller to deliver. No background worker is needed.
func (out *sink) unlockAndDeliver() {
	if out.delivering {
		out.mu.Unlock()
		return
	}
	out.delivering = true
	for len(out.pending) > 0 {
		batch := out.pending
		out.pending = nil
		out.mu.Unlock()
		for _, event := range batch {
			out.notify(event)
			if event.Kind == starriver.EventPipelineFinished && event.ParentSpanID == "" {
				close(out.done)
			}
		}
		out.mu.Lock()
		if len(out.pending) == 0 {
			clear(batch)
			out.pending = batch[:0]
		}
	}
	out.delivering = false
	out.mu.Unlock()
}

func (out *sink) start(parent *Span, event starriver.Event) *Span {
	out.mu.Lock()
	defer out.unlockAndDeliver()
	if parent != nil {
		if parent.closed {
			return nil
		}
		event.TraceID, event.ParentSpanID = parent.start.TraceID, parent.start.SpanID
	}
	event.SpanID = uuid.NewString()
	if event.Kind != starriver.EventTaskStarted {
		event.Time = time.Now()
	}
	s := &Span{sink: out, parent: parent, start: event}
	if parent != nil {
		if parent.children == nil {
			parent.children = make(map[*Span]struct{})
		}
		parent.children[s] = struct{}{}
		if event.Kind == starriver.EventAttemptStarted {
			parent.lastAttempt = event.Attempt
		}
	}
	out.pending = append(out.pending, event)
	return s
}

func (s *Span) finish(event starriver.Event) {
	s.sink.mu.Lock()
	s.closeLocked(event)
	s.sink.unlockAndDeliver()
	if s.parent == nil {
		<-s.sink.done
	}
}

// A timeout can return control to the scheduler before a nested run exits.
// Close descendants first and suppress late starts, retries and completions.
func (s *Span) closeLocked(event starriver.Event) {
	if s.closed {
		return
	}
	for child := range s.children {
		interrupted := child.start
		interrupted.Error = event.Error
		if interrupted.Error == "" {
			interrupted.Error = context.Canceled.Error()
		}
		if interrupted.Kind == starriver.EventPipelineStarted {
			interrupted.PipelineStatus = starriver.PipelineStatusFailure
		} else {
			interrupted.TaskStatus = starriver.TaskStatusFailure
		}
		child.closeLocked(interrupted)
	}
	s.closed = true
	if s.parent != nil {
		delete(s.parent.children, s)
	}
	switch s.start.Kind {
	case starriver.EventPipelineStarted:
		event.Kind = starriver.EventPipelineFinished
	case starriver.EventTaskStarted:
		event.Kind, event.Attempt = starriver.EventTaskFinished, s.lastAttempt
	case starriver.EventAttemptStarted:
		event.Kind = starriver.EventAttemptFinished
	}
	event.Time = time.Now()
	event.Duration = event.Time.Sub(s.start.Time)
	s.sink.pending = append(s.sink.pending, event)
}
