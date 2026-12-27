package flow

import (
	"context"
	"encoding/json"

	"github.com/robfig/cron/v3"
	"github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/builtin"
	"github.com/thanksloving/starriver/internal/core"
	"github.com/thanksloving/starriver/internal/observe"
	"github.com/thanksloving/starriver/internal/util"
	"github.com/thanksloving/starriver/registry"
	_ "github.com/thanksloving/starriver/repository" // 注册系统内置的组件
)

type (
	RiverEngine struct {
		WorkerConcurrency int
		Semaphore         util.Semaphore
		// Deprecated: configure logging with SetLogger and SetLogLevel.
		LoggingEnabled bool
		// Deprecated: use SetLogLevel instead.
		DebugEnabled bool
		EventHandler starriver.EventHandler
		observer     starriver.Observer
		cronClient   *cron.Cron
	}

	Option func(*RiverEngine)

	// ContextOption configures a pipeline execution.
	ContextOption = core.ContextOption
)

var (
	NewDataContext = core.NewDataContext
	// SetObserver enables events for a run and its nested workflows.
	// Pass nil to disable an engine observer for this run.
	SetObserver = core.SetObserver
	// SetTracer propagates tracing context through a run and its children.
	SetTracer = core.SetTracer
	// TraceFromContext returns the current pipeline or attempt identity.
	TraceFromContext = observe.TraceFromContext
	// SetChildEventHandler opts into events for nested pipelines.
	SetChildEventHandler = core.SetChildEventHandler
	// ErrCheckpoint identifies snapshot and restoration errors.
	ErrCheckpoint = core.ErrCheckpoint
	// ErrChildSetup identifies failures constructing a nested workflow.
	ErrChildSetup = core.ErrChildSetup
	SetRequestID  = core.SetRequestID
	// NewSharedDataStore creates a memory store with an optional snapshot codec.
	NewSharedDataStore = builtin.NewSharedDataStore
	WithCodec          = builtin.WithCodec
	SetSharedDataStore = core.SetSharedDataStore
	SetLogger          = core.SetLogger
	SetLogLevel        = core.SetLogLevel
)

func LoadPipelineByYaml(yamlConf string) (*starriver.PipelineConf, error) {
	var pc starriver.PipelineConf
	if err := yaml.Unmarshal([]byte(yamlConf), &pc); err != nil {
		return nil, err
	}
	return &pc, nil
}

func LoadPipelineByJson(jsonConf string) (*starriver.PipelineConf, error) {
	var pc starriver.PipelineConf
	if err := json.Unmarshal([]byte(jsonConf), &pc); err != nil {
		return nil, err
	}
	return &pc, nil
}

func NewPipeline(conf starriver.PipelineConf) (starriver.Pipeline, error) {
	return core.BuildPipeline(conf)
}

// Rebuild restores a blocked pipeline from a matching state and store.
func Rebuild(ctx context.Context, conf starriver.PipelineConf, taskStatuses map[string]starriver.TaskStatus,
	snapshot starriver.SharedDataStore, initialData map[string]interface{},
	opts ...core.ContextOption) (starriver.DataContext, starriver.Pipeline, error) {
	return core.Rebuild(ctx, conf, taskStatuses, snapshot, initialData, opts...)
}

// NewRiverEngine new a river engine
func NewRiverEngine(options ...Option) *RiverEngine {
	re := &RiverEngine{
		WorkerConcurrency: 200,
		cronClient:        cron.New(cron.WithSeconds()),
	}
	for _, option := range options {
		option(re)
	}
	re.Semaphore = util.NewSemaphore(re.WorkerConcurrency)
	return re
}

func SetEventHandler(eventHandler starriver.EventHandler) Option {
	return func(re *RiverEngine) {
		re.EventHandler = eventHandler
	}
}

// SetEngineObserver supplies a default observer for Run and Schedule.
// A data context configured with SetObserver takes precedence.
func SetEngineObserver(observer starriver.Observer) Option {
	return func(re *RiverEngine) { re.observer = observer }
}

func GetComponents() []*starriver.Component {
	return registry.GetAllComponents()
}

func (re *RiverEngine) CronRun(spec string, pipelineConf starriver.PipelineConf, data map[string]interface{}) {
	if err := re.Schedule(spec, pipelineConf, data); err != nil {
		logrus.Errorf("[Cron] spec=%q: %v", spec, err)
	}
}

// Schedule registers a six-field cron expression and reports registration errors.
func (re *RiverEngine) Schedule(spec string, pipelineConf starriver.PipelineConf, data map[string]any) error {
	pipelineConf = util.CloneConfig(pipelineConf)
	entryID, err := re.cronClient.AddFunc(spec, func() {
		pipeline, err := NewPipeline(pipelineConf)
		if err != nil {
			logrus.Errorf("[Cron] NewPipeline error %v", err)
			return
		}
		dataContext := NewDataContext(context.Background(), pipeline, data)
		result := re.Run(dataContext, pipeline)
		dataContext.Infof("[Cron] spec=%q pipeline=%q status=%s error=%v", spec, pipeline.GetName(), result.Status, result.Error)
	})
	if err != nil {
		return err
	}
	logrus.Infof("[Cron] spec=%q pipeline=%q entryID=%d", spec, pipelineConf.Name, entryID)
	re.cronClient.Start()
	return nil
}

func (re *RiverEngine) Run(dataContext starriver.DataContext, pipeline starriver.Pipeline) (result starriver.Result) {
	if err := core.CheckContext(dataContext, pipeline); err != nil {
		return starriver.Result{Status: starriver.PipelineStatusFailure, Error: err}
	}
	defer func() { core.NotifyEnd(re.EventHandler, dataContext, result.Status) }()
	core.NotifyStart(re.EventHandler, dataContext, pipeline.GetStatus())
	span := core.StartObservation(dataContext, pipeline, re.observer)
	if span != nil {
		defer func() { span.FinishPipeline(result) }()
	}
	select {
	case re.Semaphore <- struct{}{}:
		defer re.Semaphore.Release()
	case <-dataContext.Done():
		dataContext.Release()
		return starriver.Result{Status: starriver.PipelineStatusFailure, Error: dataContext.Err()}
	}
	return core.RunObserved(dataContext, pipeline, span)
}

func (re *RiverEngine) Destroy() {
	re.cronClient.Stop()
}
