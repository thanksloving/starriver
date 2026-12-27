package util

import (
	"context"
	"sync"
	"time"
)

// RunContext holds the context local to a pipeline, task or attempt. The
// scheduler may read it while a component adds a value or a tighter deadline.
type RunContext struct {
	mu   sync.RWMutex
	ctx  context.Context
	wake context.CancelFunc
}

func NewRunContext(ctx context.Context, wake context.CancelFunc) RunContext {
	return RunContext{ctx: ctx, wake: wake}
}

func (c *RunContext) Context() context.Context {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.ctx
}

func (c *RunContext) Deadline() (time.Time, bool) { return c.Context().Deadline() }
func (c *RunContext) Done() <-chan struct{}       { return c.Context().Done() }
func (c *RunContext) Err() error                  { return c.Context().Err() }
func (c *RunContext) Value(key any) any           { return c.Context().Value(key) }

func (c *RunContext) WithValue(key, value any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ctx = context.WithValue(c.ctx, key, value)
}

func (c *RunContext) WithTimeout(d time.Duration) context.CancelFunc {
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, d)
	c.ctx = ctx
	// A worker can ignore an attempt deadline installed after dispatch.
	// Wake the scheduler even in that case.
	if c.wake != nil {
		context.AfterFunc(ctx, func() {
			if ctx.Err() == context.DeadlineExceeded {
				c.wake()
			}
		})
	}
	return cancel
}

// BindTraceContext adds the tracer's context before dispatch, without
// replacing a deadline that may have been installed by another callback.
func (c *RunContext) BindTraceContext(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Done() == ctx.Done() {
		c.ctx = ctx
	}
}
