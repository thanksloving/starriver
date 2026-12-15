package core

import (
	"errors"
	"fmt"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/builtin"
	"github.com/thanksloving/starriver/registry"
)

// Child execution inherits policy but never its parent's mutable store or
// engine slot. Custom stores can provide an isolated store per child.
type childStoreFactory interface {
	NewChildStore() starriver.SharedDataStore
}

type childOptionsKey struct{}
type childOptions struct {
	logger starriver.Logger
	store  childStoreFactory
	events starriver.EventHandler
}

func SetChildEventHandler(events starriver.EventHandler) ContextOption {
	return func(dc *dataContext) { dc.childEvents = events }
}

// RunChild reports setup and checkpoint errors separately from business
// failures so the loop policy can only suppress the latter.
func RunChild(parent starriver.DataContext, taskID string, conf starriver.PipelineConf,
	input map[string]any, requestID string, states map[string]starriver.TaskStatus,
	snapshot []byte) (starriver.Result, error) {
	if err := parent.Err(); err != nil {
		return starriver.Result{}, err
	}
	var child *pipeline
	var err error
	if p, ok := parent.Pipeline().(*pipeline); ok {
		if compiled := p.children[taskID]; compiled != nil {
			child, err = compiled.start(p.walker.budget, nil)
		} else {
			child, err = build(conf, p.catalog, p.depth+1, p.walker.budget)
		}
	} else {
		child, err = build(conf, registry.Snapshot(), 1, nil)
	}
	if err != nil {
		return starriver.Result{}, fmt.Errorf("build child %q: %w", conf.Name, err)
	}
	ctx := parent.Context()
	policy, _ := ctx.Value(childOptionsKey{}).(childOptions)
	opts := []ContextOption{SetRequestID(requestID), SetChildEventHandler(policy.events)}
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
		return starriver.Result{}, errors.New("nil child store")
	}
	if states != nil {
		input = nil // The child may already have updated or removed its initial values.
		if err := store.Unmarshal(snapshot); err != nil {
			return starriver.Result{}, fmt.Errorf("%w: restore child data: %w", ErrCheckpoint, err)
		}
		if err := child.restore(ctx, states, store); err != nil {
			return starriver.Result{}, fmt.Errorf("%w: restore child: %w", ErrCheckpoint, err)
		}
	}
	opts = append(opts, SetSharedDataStore(store))
	dc := NewDataContext(ctx, child, input, opts...)
	if policy.events != nil {
		if states != nil {
			policy.events.OnResume(dc)
		} else {
			policy.events.OnStart(dc)
		}
	}
	result := child.Run(dc)
	if policy.events != nil {
		if result.Status == starriver.PipelineStatusBlocked {
			policy.events.OnBlocked(dc)
		} else {
			policy.events.OnEnd(dc)
		}
	}
	if errors.Is(result.Error, ErrCheckpoint) {
		return result, result.Error
	}
	return result, nil
}
