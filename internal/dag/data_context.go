package dag

import (
	"context"
	"sync"
	"time"

	"github.com/thanksloving/starriver"
)

type nodeDataContext struct {
	PrevTaskIDList []string
	Properties     map[string]interface{}
	mu             sync.RWMutex
	ctx            context.Context
	starriver.DataContext
}

func newNodeDataContext(dataContext starriver.DataContext, timeout *time.Duration) (newContext *nodeDataContext, cancel context.CancelFunc) {
	var ctx context.Context
	if timeout != nil {
		ctx, cancel = context.WithTimeout(dataContext.Context(), *timeout)
	} else {
		ctx, cancel = context.WithCancel(dataContext.Context())
	}
	return &nodeDataContext{
		ctx:         ctx,
		DataContext: dataContext,
		Properties:  make(map[string]interface{}),
	}, cancel
}

func (ndc *nodeDataContext) AppendProperties(properties map[string]interface{}) {
	for k, v := range properties {
		if _, ok := ndc.Properties[k]; !ok {
			ndc.Properties[k] = v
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
	return cancel
}

// A worker may return after its deadline. Discard late writes even if the
// parent pipeline is still processing another branch.
func (ndc *nodeDataContext) Set(key string, value any) bool {
	return ndc.Err() == nil && ndc.DataContext.Set(key, value)
}
func (ndc *nodeDataContext) Del(key string) {
	if ndc.Err() == nil {
		ndc.DataContext.Del(key)
	}
}
func (ndc *nodeDataContext) SetCurrentNodeData(id string, data map[string]any) {
	if ndc.Err() == nil {
		ndc.DataContext.SetCurrentNodeData(id, data)
	}
}
