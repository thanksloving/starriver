package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/builtin"
	"github.com/thanksloving/starriver/internal/observe"
)

// Child execution inherits policy but never its parent's mutable store or
// engine slot. Custom stores can provide an isolated store per child.
type childStoreFactory interface {
	NewChildStore() starriver.SharedDataStore
}

type childOptionsKey struct{}
type childOptions struct {
	logger     starriver.Logger
	store      childStoreFactory
	events     starriver.EventHandler
	inlineJSON bool
}

func SetChildEventHandler(events starriver.EventHandler) ContextOption {
	return func(dc *dataContext) { dc.childEvents = events }
}

var ErrChildSetup = errors.New("child pipeline setup error")

func infrastructureError(err error) bool {
	return errors.Is(err, ErrCheckpoint) || errors.Is(err, ErrChildSetup)
}

type ChildRequest struct {
	// A Loop can cancel peer iterations without stopping the parent.
	Context    context.Context
	Iteration  int
	TaskID     string
	Definition starriver.PipelineConf
	Input      map[string]any
	RequestID  string
	Checkpoint *ChildCheckpoint
}

// ChildLimit caps worker creation before iterations start waiting for
// shared leaf slots. Siblings still compete for the live budget.
func ChildLimit(parent starriver.DataContext, limit int) int {
	if p, ok := parent.Pipeline().(*pipeline); ok {
		for b := p.walker.budget; b != nil; b = b.parent {
			limit = min(limit, cap(b.slots))
		}
	}
	return limit
}

// RunChild reports setup and checkpoint errors separately from business
// failures so the loop policy can only suppress the latter.
func RunChild(parent starriver.DataContext, req ChildRequest) (starriver.Result, error) {
	ctx := req.Context
	if ctx == nil {
		ctx = parent.Context()
	}
	if err := ctx.Err(); err != nil {
		return starriver.Result{}, err
	}
	var child *pipeline
	var err error
	if p, ok := parent.Pipeline().(*pipeline); ok {
		nested, configured := p.children[req.TaskID]
		if !configured {
			// A component can also be invoked directly with a pipeline's
			// context. Keep its pinned catalog and nesting limit.
			nested.source = p.source.child(nil)
		}
		if compiled := nested.compiled; compiled != nil {
			child, err = compiled.start(p.walker.budget, nil)
		} else {
			child, err = nested.source.build(req.Definition, p.walker.budget)
		}
	} else {
		child, err = newCompiler().child(nil).build(req.Definition, nil)
	}
	if err != nil {
		return starriver.Result{}, fmt.Errorf("%w: build child %q: %w", ErrChildSetup, req.Definition.Name, err)
	}
	policy, _ := ctx.Value(childOptionsKey{}).(childOptions)
	opts := []ContextOption{SetRequestID(req.RequestID), SetChildEventHandler(policy.events)}
	if policy.logger != nil {
		opts = append(opts, SetLogger(policy.logger))
	}
	var store starriver.SharedDataStore
	if policy.store != nil {
		store = policy.store.NewChildStore()
	} else {
		store = builtin.NewSharedDataStore()
	}
	if store == nil {
		return starriver.Result{}, fmt.Errorf("%w: nil child store", ErrChildSetup)
	}
	scope, err := childScope(ctx, req)
	if err != nil {
		return starriver.Result{}, err
	}
	running := scope != nil && scope.progress.Running
	if running {
		req.Checkpoint = &ChildCheckpoint{State: scope.progress.State, Snapshot: scope.progress.Snapshot}
	}
	if cp := req.Checkpoint; cp != nil {
		req.Input = nil // The child may already have updated or removed its initial values.
		if err := store.Unmarshal(cp.Snapshot); err != nil {
			return starriver.Result{}, fmt.Errorf("%w: restore child data: %w", ErrCheckpoint, err)
		}
		if err := child.restore(ctx, cp.State, store, running); err != nil {
			return starriver.Result{}, fmt.Errorf("%w: restore child: %w", ErrCheckpoint, err)
		}
	}
	opts = append(opts, SetSharedDataStore(store))
	dc := NewDataContext(ctx, child, req.Input, opts...)
	observe.SetIteration(dc, req.Iteration)
	scope.attach(dc, child)
	NotifyStart(policy.events, dc, child.GetStatus())
	result := child.Run(dc)
	NotifyEnd(policy.events, dc, result.Status)
	if infrastructureError(result.Error) {
		return result, result.Error
	}
	return result, nil
}
