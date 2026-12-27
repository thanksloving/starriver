package core

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/builtin"
)

type (
	ContextOption func(*dataContext)

	dataContext struct {
		requestID string
		traceID   string
		mu        sync.RWMutex
		ctx       context.Context
		cancel    context.CancelFunc

		childEvents     starriver.EventHandler
		pipeline        starriver.Pipeline
		SharedDataStore starriver.SharedDataStore
		Logger          starriver.Logger
	}
)

var _ starriver.DataContext = (*dataContext)(nil)

func NewDataContext(ctx context.Context, pipeline starriver.Pipeline, initialData map[string]interface{},
	opts ...ContextOption) starriver.DataContext {
	if pipeline == nil {
		panic("pipeline is nil")
	}
	sc := new(dataContext)
	sc.ctx, sc.cancel = context.WithCancel(ctx)
	sc.Logger = builtin.NewLogger()
	sc.Logger.SetLoggerLevel(starriver.DebugLevel)
	for _, opt := range opts {
		opt(sc)
	}
	if sc.requestID == "" {
		if traceID, ok := ctx.Value("X-B3-Traceid").(string); ok && traceID != "" {
			sc.requestID = traceID
		} else {
			sc.requestID = uuid.New().String()
		}
	}
	if sc.SharedDataStore == nil {
		sc.SharedDataStore = builtin.NewSharedDataStore()
	}
	factory, _ := sc.SharedDataStore.(childStoreFactory)
	sc.ctx = context.WithValue(sc.ctx, childOptionsKey{}, childOptions{logger: sc.Logger, store: factory, events: sc.childEvents, inlineJSON: builtin.UsesDefaultJSON(sc.SharedDataStore)})
	sc.pipeline = pipeline
	sc.traceID = sc.requestID
	sc.requestID = fmt.Sprintf("%s#%s", pipeline.GetName(), sc.requestID)
	sc.Configure(pipeline.GetName(), sc.requestID)
	for k, v := range initialData {
		sc.SharedDataStore.Set(ctx, k, v)
	}
	return sc
}

func SetLogLevel(level starriver.LogLevel) ContextOption {
	return func(dc *dataContext) {
		dc.Logger.SetLoggerLevel(level)
	}
}

func SetRequestID(requestID string) ContextOption {
	return func(dc *dataContext) {
		dc.requestID = requestID
	}
}

func SetSharedDataStore(sharedDataStore starriver.SharedDataStore) ContextOption {
	return func(dc *dataContext) {
		dc.SharedDataStore = sharedDataStore
	}
}

func SetLogger(logger starriver.Logger) ContextOption {
	return func(dc *dataContext) {
		dc.Logger = logger
	}
}

func (dc *dataContext) Release() {
	// Event handlers and cancelled workers may still hold this context.
	dc.cancel()
}

func (dc *dataContext) Env(key string) (interface{}, bool) {
	return dc.pipeline.Env(key)
}

func (dc *dataContext) Context() context.Context {
	dc.mu.RLock()
	defer dc.mu.RUnlock()
	return dc.ctx
}

func (dc *dataContext) Pipeline() starriver.Pipeline {
	return dc.pipeline
}

func (dc *dataContext) GetRequestID() string {
	return dc.requestID
}

func (dc *dataContext) Deadline() (deadline time.Time, ok bool) {
	return dc.Context().Deadline()
}

func (dc *dataContext) Done() <-chan struct{} {
	return dc.Context().Done()
}

func (dc *dataContext) Err() error {
	return dc.Context().Err()
}

func (dc *dataContext) Value(key any) any {
	return dc.Context().Value(key)
}

func (dc *dataContext) WithValue(key, value any) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	dc.ctx = context.WithValue(dc.ctx, key, value)
}

func (dc *dataContext) Stop() {
	dc.cancel()
}

func (dc *dataContext) WithTimeout(timeout time.Duration) context.CancelFunc {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	var cancel context.CancelFunc
	dc.ctx, cancel = context.WithTimeout(dc.ctx, timeout)
	return cancel
}

func (dc *dataContext) Store() starriver.SharedDataStore { return dc.SharedDataStore }
