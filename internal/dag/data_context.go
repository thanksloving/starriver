package dag

import (
	"context"
	"sync"
	"time"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/util"
)

type nodeDataContext struct {
	retries        int
	PrevTaskIDList []string
	Properties     map[string]interface{}
	mu             sync.RWMutex
	ctx            context.Context
	cancel         context.CancelFunc
	starriver.DataContext
}

func newNodeDataContext(dataContext starriver.DataContext, timeout *time.Duration) (*nodeDataContext, context.CancelFunc) {
	return newNodeWithParent(dataContext, dataContext.Context(), timeout)
}

func newNodeWithParent(dataContext starriver.DataContext, parent context.Context, timeout *time.Duration) (*nodeDataContext, context.CancelFunc) {
	var ctx context.Context
	var cancel context.CancelFunc
	if timeout != nil {
		ctx, cancel = context.WithTimeout(parent, *timeout)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	return &nodeDataContext{
		ctx:         ctx,
		cancel:      cancel,
		DataContext: dataContext,
		Properties:  make(map[string]interface{}),
	}, cancel
}

// Attempts share the admitted inputs and the task deadline. A component's
// local context changes and writes after cancellation stay in that attempt.
func (ndc *nodeDataContext) newAttempt(timeout time.Duration) (*nodeDataContext, context.CancelFunc) {
	var limit *time.Duration
	if timeout > 0 {
		limit = &timeout
	}
	attempt, cancel := newNodeWithParent(ndc.DataContext, ndc.Context(), limit)
	attempt.PrevTaskIDList = ndc.PrevTaskIDList
	attempt.AppendProperties(ndc.Properties)
	return attempt, cancel
}

func (ndc *nodeDataContext) Attempt() int { return ndc.retries + 1 }

func (ndc *nodeDataContext) AppendProperties(properties map[string]interface{}) {
	for k, v := range properties {
		if _, ok := ndc.Properties[k]; !ok {
			ndc.Properties[k] = util.CloneConfig(v)
		}
	}
}

func (ndc *nodeDataContext) AppendPrevTask(taskID string) {
	ndc.PrevTaskIDList = append(ndc.PrevTaskIDList, taskID)
}

// Get get value by key, first it will find it in edge's properties, then depend node's output, and finally in the shared data store.
func (ndc *nodeDataContext) Get(key string) (interface{}, bool) {
	if val, ok := ndc.Properties[key]; ok {
		return val, ok
	}
	for _, dependTaskID := range ndc.PrevTaskIDList {
		if val, ok := ndc.GetDependNodeValue(dependTaskID, key); ok {
			return val, ok
		}
	}
	if store := ndc.store(); store != nil {
		return store.Get(ndc, key)
	}
	return ndc.DataContext.Get(key)
}

func (ndc *nodeDataContext) Context() context.Context {
	ndc.mu.RLock()
	defer ndc.mu.RUnlock()
	return ndc.ctx
}

func (ndc *nodeDataContext) Deadline() (deadline time.Time, ok bool) {
	return ndc.Context().Deadline()
}

func (ndc *nodeDataContext) Done() <-chan struct{} {
	return ndc.Context().Done()
}

func (ndc *nodeDataContext) Err() error {
	return ndc.Context().Err()
}

func (ndc *nodeDataContext) Value(key any) any {
	return ndc.Context().Value(key)
}

// Context changes made by a component are local to that node.
func (ndc *nodeDataContext) WithValue(key, value any) {
	ndc.mu.Lock()
	defer ndc.mu.Unlock()
	ndc.ctx = context.WithValue(ndc.ctx, key, value)
}

func (ndc *nodeDataContext) WithTimeout(d time.Duration) context.CancelFunc {
	ndc.mu.Lock()
	defer ndc.mu.Unlock()
	ctx, cancel := context.WithTimeout(ndc.ctx, d)
	ndc.ctx = ctx
	// Wake the scheduler even if Execute ignores a deadline installed after dispatch.
	if ndc.cancel != nil {
		context.AfterFunc(ctx, func() {
			if ctx.Err() == context.DeadlineExceeded {
				ndc.cancel()
			}
		})
	}
	return cancel
}

// A worker may return after its deadline. Discard late writes even if the
// parent pipeline is still processing another branch.
func (ndc *nodeDataContext) Set(key string, value any) bool {
	if ndc.Err() != nil {
		return false
	}
	if store := ndc.store(); store != nil {
		return store.Set(ndc, key, value)
	}
	return ndc.DataContext.Set(key, value)
}
func (ndc *nodeDataContext) Del(key string) {
	if ndc.Err() == nil {
		if store := ndc.store(); store != nil {
			store.Del(ndc, key)
			return
		}
		ndc.DataContext.Del(key)
	}
}
func (ndc *nodeDataContext) SetCurrentNodeData(id string, data map[string]any) {
	if ndc.Err() == nil {
		if store := ndc.store(); store != nil {
			store.SetCurrentNodeData(ndc, id, data)
			return
		}
		ndc.DataContext.SetCurrentNodeData(id, data)
	}
}

func (ndc *nodeDataContext) store() starriver.SharedDataStore {
	if dc, ok := ndc.DataContext.(interface {
		Store() starriver.SharedDataStore
	}); ok {
		return dc.Store()
	}
	return nil
}

func (ndc *nodeDataContext) GetDependNodeValue(id, key string) (any, bool) {
	if store := ndc.store(); store != nil {
		return store.GetDependNodeValue(ndc, id, key)
	}
	return ndc.DataContext.GetDependNodeValue(id, key)
}
