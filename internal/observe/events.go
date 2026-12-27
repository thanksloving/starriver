package observe

import (
	"time"

	"github.com/thanksloving/starriver"
)

type iterationKey struct{}

func SetIteration(dc starriver.DataContext, iteration int) {
	dc.WithValue(iterationKey{}, iteration)
}

func StartPipeline(dc starriver.DataContext, target starriver.Pipeline, tasks []starriver.Task, traceID string, fallback starriver.Observer, log *Log) *Span {
	parent := FromContext(dc.Context())
	var out *sink
	if parent != nil && log == nil {
		out = parent.sink
	} else {
		observer, configured := dc.Value(observerKey{}).(starriver.Observer)
		if !configured {
			observer = fallback
		}
		tracer, _ := dc.Value(tracerKey{}).(starriver.SpanStarter)
		if log == nil && observer == nil && tracer == nil {
			return nil
		}
		parent = nil
		out = &sink{log: log, observer: observer, tracer: tracer, done: make(chan struct{})}
	}
	iteration, _ := dc.Value(iterationKey{}).(int)
	requestID := dc.GetRequestID()
	if traceID == "" {
		traceID = requestID
	}
	s := out.start(dc.Context(), parent, starriver.Event{
		Topology: starriver.Describe(tasks), Kind: starriver.EventPipelineStarted,
		Iteration: iteration, Pipeline: target.GetName(), RequestID: requestID,
		PipelineStatus: target.GetStatus(), TraceContext: starriver.TraceContext{TraceID: traceID},
	})
	if s != nil {
		s.components = make(map[string]string, len(tasks))
		for _, t := range tasks {
			s.components[t.ID] = t.Name
		}
	}
	return s
}

func (s *Span) StartTask(dc starriver.DataContext, id string, status starriver.TaskStatus, started time.Time) *Span {
	if s == nil {
		return nil
	}
	event := s.start
	event.Kind, event.Time = starriver.EventTaskStarted, started
	event.TaskStatus, event.PipelineStatus = status, ""
	event.TaskID, event.Component = id, s.components[id]
	task := s.sink.start(dc.Context(), s, event)
	if task != nil && task.trace != nil {
		task.Bind(dc)
	}
	return task
}

func (s *Span) StartAttempt(dc starriver.DataContext, number int) *Span {
	if s == nil {
		return nil
	}
	event := s.start
	event.Kind = starriver.EventAttemptStarted
	event.TaskStatus, event.Attempt = "", number
	attempt := s.sink.start(dc.Context(), s, event)
	attempt.Bind(dc)
	return attempt
}

func (s *Span) FinishPipeline(result starriver.Result) {
	if s == nil {
		return
	}
	event := s.start
	event.PipelineStatus = result.Status
	if result.Error != nil {
		event.Error = result.Error.Error()
	}
	s.finish(event, result.Error)
}

// FinishTask records either an attempt response or a final routing decision.
func (s *Span) FinishTask(status starriver.TaskStatus, pass bool, err error) {
	if s == nil {
		return
	}
	event := s.start
	event.TaskStatus, event.Pass = status, pass
	if err != nil {
		event.Error = err.Error()
	}
	s.finish(event, err)
}

func (s *Span) Retry(number int, delay time.Duration, err error) {
	if s == nil {
		return
	}
	event := s.start
	event.Kind = starriver.EventRetryScheduled
	event.TaskStatus, event.Attempt, event.RetryDelay = starriver.TaskStatusFailure, number, delay
	if err != nil {
		event.Error = err.Error()
	}
	s.sink.mu.Lock()
	defer s.sink.unlockAndDeliver()
	if !s.closed {
		event.Time = time.Now()
		s.enqueue(event, err)
	}
}
