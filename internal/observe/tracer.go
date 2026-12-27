package observe

import (
	"context"
	"sync"

	"github.com/thanksloving/starriver"
)

type tracerKey struct{}

func SetTracer(dc starriver.DataContext, start starriver.SpanStarter) {
	dc.WithValue(tracerKey{}, start)
}

type trace struct {
	ctx    context.Context
	record func(starriver.Event, error)
}

// Starting a span is synchronous with binding its context, even when another
// goroutine is delivering observer events. A concurrent timeout can also
// finalize a span before Bind. OnceValue gives both paths the same handle.
func newTrace(start starriver.SpanStarter, ctx context.Context, event starriver.Event) func() trace {
	return sync.OnceValue(func() (t trace) {
		defer func() { _ = recover() }()
		wrapped, record := start(ctx, event)
		t.record = record
		// A tracer adds values only. A detached or separately canceled
		// context must never override the scheduler's cancellation chain.
		if wrapped != nil && wrapped.Done() == ctx.Done() {
			t.ctx = wrapped
		}
		return t
	})
}

type delivery struct {
	event starriver.Event
	trace func() trace
	err   error
}

func (d delivery) report() {
	defer func() { _ = recover() }()
	t := d.trace()
	switch d.event.Kind {
	case starriver.EventPipelineStarted, starriver.EventTaskStarted, starriver.EventAttemptStarted:
		return
	}
	if t.record != nil {
		t.record(d.event, d.err)
	}
}
