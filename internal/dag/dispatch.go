package dag

import (
	"context"
	"time"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/observe"
)

// Only the scheduler updates dependency counts and outcomes. Workers receive
// a fully prepared node context and send back one result.
type dispatch struct {
	vertex  Vertex
	span    *observe.Span
	node    *nodeDataContext
	cancel  context.CancelFunc
	retries int
	policy  *starriver.RetryPolicy
}

func (task dispatch) run(callback WalkFunc) (result Result) {
	attempt, cancel := task.node, task.cancel
	if task.policy != nil {
		attempt, cancel = task.node.newAttempt(task.policy.AttemptTimeout)
		attempt.retries = task.retries
	}
	span := task.span.StartAttempt(attempt, attempt.Attempt())
	if span != nil {
		defer func() { result.recordFinish(span) }()
	}
	defer cancel()
	return callback(attempt, task.vertex)
}

// Project an attempt or final task decision into immutable event fields.
func (state TaskState) recordFinish(span *observe.Span) {
	span.FinishTask(state.Status, state.Pass, state.Err)
}

type taskResult struct {
	task           dispatch
	response       Result
	expiredInQueue bool
}

// The scheduler owns both counters. Only running attempts occupy capacity.
// A pending retry waits for a free slot or reports its own deadline, whichever
// comes first. The unbuffered handoff keeps cancellation live after backoff.
type dispatcher struct {
	callback        WalkFunc
	limit           int
	active, waiting int
	results         chan taskResult
	retries         chan dispatch
}

func newDispatcher(limit int, callback WalkFunc) *dispatcher {
	return &dispatcher{limit: limit, callback: callback, results: make(chan taskResult, limit), retries: make(chan dispatch)}
}

func (q *dispatcher) start(task dispatch) {
	q.active++
	go func() {
		q.results <- taskResult{task: task, response: task.run(q.callback)}
	}()
}

func (q *dispatcher) retry(task dispatch, err error) time.Time {
	task.retries++
	delay := task.policy.Delay(task.retries)
	task.span.Retry(task.retries, delay, err)
	at := time.Now().Add(delay)
	q.wait(task, delay)
	return at
}

// A recovered delay also goes through the scheduler handoff. It does not
// consume a slot or emit a second retry.scheduled event.
func (q *dispatcher) wait(task dispatch, delay time.Duration) {
	q.waiting++
	go func() {
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-task.node.Done():
				timer.Stop()
			}
		}
		select {
		case q.retries <- task:
		case <-task.node.Done():
			q.results <- taskResult{task: task, response: Failure(task.node.Err()), expiredInQueue: true}
		}
	}()
}

func (q *dispatcher) next() taskResult {
	for {
		var ready <-chan dispatch
		if q.active < q.limit {
			ready = q.retries
		}
		select {
		case task := <-ready:
			q.waiting--
			// Cancellation and the handoff can both win the sender's select.
			if err := task.node.Err(); err != nil {
				return taskResult{task: task, response: Failure(err)}
			}
			q.start(task)
		case result := <-q.results:
			if result.expiredInQueue {
				q.waiting--
			} else {
				q.active--
			}
			return result
		}
	}
}
