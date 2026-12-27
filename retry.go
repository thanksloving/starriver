package starriver

import (
	"context"
	"errors"
	"math"
	"time"
)

// RetryableError lets a component classify a failure, including through %w.
type RetryableError interface {
	error
	Retryable() bool
}

// Allows reports whether an ordinary component error is eligible for retry.
// The scheduler also checks the response status, remaining budget and context.
func (p *RetryPolicy) Allows(err error) bool {
	if p == nil || p.MaxRetries <= 0 || err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var classified RetryableError
	if errors.As(err, &classified) {
		return classified.Retryable()
	}
	if !p.OnlyTransient || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var timeout interface{ Timeout() bool }
	return errors.As(err, &timeout) && timeout.Timeout()
}

type classifiedError struct {
	cause     error
	retryable bool
}

func (e *classifiedError) Error() string   { return e.cause.Error() }
func (e *classifiedError) Unwrap() error   { return e.cause }
func (e *classifiedError) Retryable() bool { return e.retryable }

// Transient marks an error as retryable under an enabled retry policy.
func Transient(err error) error {
	if err == nil {
		return nil
	}
	return &classifiedError{cause: err, retryable: true}
}

// Permanent prevents retries, even when ordinary errors are retryable.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &classifiedError{cause: err}
}

// Delay returns the wait before a one-based retry. Doubling saturates at
// MaxDelay, or the maximum duration when no cap was configured.
func (p RetryPolicy) Delay(retry int) time.Duration {
	if retry <= 0 || p.InitialDelay <= 0 {
		return 0
	}
	limit := p.MaxDelay
	if limit <= 0 {
		limit = math.MaxInt64
	}
	shift := uint(retry - 1)
	if p.InitialDelay > limit>>shift {
		return limit
	}
	return p.InitialDelay << shift
}

// Attempt returns the one-based attempt number. Resuming a blocked task
// continues the current attempt. Contexts without retry metadata return 1.
func Attempt(dc DataContext) int {
	if task, ok := dc.(interface{ Attempt() int }); ok {
		return task.Attempt()
	}
	return 1
}
