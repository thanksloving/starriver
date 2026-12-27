package dag

import (
	"context"
	"time"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/util"
)

// Inherit the pipeline's store and logger, keeping context operations
// local to this node through RunContext's shallower embedding.
type parentData struct{ starriver.DataContext }

type nodeDataContext struct {
	retries        int
	PrevTaskIDList []string
	Properties     map[string]interface{}
	util.RunContext
	parentData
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
		RunContext: util.NewRunContext(ctx, cancel),
		parentData: parentData{dataContext},
		Properties: make(map[string]interface{}),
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
