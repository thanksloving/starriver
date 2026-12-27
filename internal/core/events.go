package core

import (
	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/observe"
)

// SetTracer propagates tracing context alongside ordinary observers.
func SetTracer(start starriver.SpanStarter) ContextOption {
	return func(dc *dataContext) { observe.SetTracer(dc, start) }
}

// SetObserver enables execution events for a data context.
func SetObserver(observer starriver.Observer) ContextOption {
	return func(dc *dataContext) { observe.SetObserver(dc, observer) }
}

// StartObservation opens the engine's root span before admission so a
// canceled wait is visible without creating any task events.
func StartObservation(dc starriver.DataContext, target starriver.Pipeline, fallback starriver.Observer) *observe.Span {
	// A decorator may forward Run to the pipeline that owns the context.
	var tasks []starriver.Task
	var log *observe.Log
	var traceID string
	if p, ok := dc.Pipeline().(*pipeline); ok {
		tasks, traceID, log = p.definition.Pipeline, p.traceID, p.log
	}
	if source, ok := dc.(*dataContext); ok && traceID == "" {
		traceID = source.traceID
	}
	return observe.StartPipeline(dc, target, tasks, traceID, fallback, log)
}

type forwardedRunKey struct{}

// RunObserved attaches the engine's span only to the admitted run.
func RunObserved(dc starriver.DataContext, target starriver.Pipeline, span *observe.Span) starriver.Result {
	if p, ok := target.(*pipeline); ok {
		return p.run(dc, span)
	}
	if span != nil {
		if owner, ok := dc.Pipeline().(*pipeline); ok {
			dc.WithValue(forwardedRunKey{}, owner)
		}
		span.Bind(dc)
	}
	return target.Run(dc)
}

func NotifyStart(events starriver.EventHandler, dc starriver.DataContext, status starriver.PipelineStatus) {
	if events == nil {
		return
	}
	if status == starriver.PipelineStatusBlocked {
		events.OnResume(dc)
	} else {
		events.OnStart(dc)
	}
}

func NotifyEnd(events starriver.EventHandler, dc starriver.DataContext, status starriver.PipelineStatus) {
	if events == nil {
		return
	}
	if status == starriver.PipelineStatusBlocked {
		events.OnBlocked(dc)
	} else {
		events.OnEnd(dc)
	}
}
