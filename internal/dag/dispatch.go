package dag

import (
	"context"
	"time"

	"github.com/thanksloving/starriver"
)

// Only the scheduler updates dependency counts and outcomes. Workers receive
// a fully prepared node context and send back one result.
type dispatch struct {
	vertex  Vertex
	node    *nodeDataContext
	cancel  context.CancelFunc
	retries int
	policy  *starriver.RetryPolicy
}

func (task dispatch) run(callback WalkFunc) Result {
	if task.policy == nil {
		defer task.cancel()
		return callback(task.node, task.vertex)
	}
	attempt, cancel := task.node.newAttempt(task.policy.AttemptTimeout)
	defer cancel()
	attempt.retries = task.retries
	return callback(attempt, task.vertex)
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

func (q *dispatcher) retry(task dispatch) {
	q.waiting++
	task.retries++
	go func() {
		if delay := task.policy.Delay(task.retries); delay > 0 {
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
