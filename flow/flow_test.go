package flow

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

func TestCronRun_MultipleExecution(t *testing.T) {
	var runs atomic.Int32
	registerTask("CronCount", func(dc starriver.DataContext) starriver.Response {
		runs.Add(1)
		return helper.NewSuccessResponse()
	})
	re := NewRiverEngine()
	defer re.Destroy()
	conf := starriver.PipelineConf{Name: "cron", Pipeline: []starriver.Task{{ID: "count", Name: "CronCount"}}}
	re.CronRun("0 0 0 1 1 *", conf, nil)
	entries := re.cronClient.Entries()
	require.Len(t, entries, 1)
	entries[0].Job.Run()
	entries[0].Job.Run()
	assert.EqualValues(t, 2, runs.Load())
}

func TestRiverEngine_CancelWaiting(t *testing.T) {
	re := NewRiverEngine(func(e *RiverEngine) { e.WorkerConcurrency = 1 })
	defer re.Destroy()
	re.Semaphore.Acquire()
	defer re.Semaphore.Release()
	p, err := NewPipeline(starriver.PipelineConf{Pipeline: []starriver.Task{{ID: "root", Name: "@Any"}}})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	dc := NewDataContext(ctx, p, nil)
	done := make(chan starriver.Result, 1)
	go func() { done <- re.Run(dc, p) }()
	cancel()
	select {
	case result := <-done:
		assert.ErrorIs(t, result.Error, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("cancelled job waited for an engine slot")
	}
}

func TestGetComponents_JSON(t *testing.T) {
	data, err := json.Marshal(GetComponents())
	require.NoError(t, err)
	assert.Contains(t, string(data), "SubPipeline")
}

type eventRecorder struct {
	starriver.EventHandler
	end func(starriver.DataContext)
}

func (*eventRecorder) OnStart(starriver.DataContext)    {}
func (h *eventRecorder) OnEnd(dc starriver.DataContext) { h.end(dc) }

func TestRiverEngine_EndAfterRelease(t *testing.T) {
	events := &eventRecorder{}
	engine := NewRiverEngine(SetEventHandler(events), func(re *RiverEngine) { re.WorkerConcurrency = 1 })
	defer engine.Destroy()
	conf := starriver.PipelineConf{Pipeline: []starriver.Task{{ID: "root", Name: "@any"}}}
	var calls int
	events.end = func(dc starriver.DataContext) {
		calls++
		assert.NotEmpty(t, dc.GetRequestID())
		assert.Equal(t, starriver.PipelineStatusSuccess, dc.Pipeline().GetStatus())
		if calls == 1 {
			p, err := NewPipeline(conf)
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			assert.NoError(t, engine.Run(NewDataContext(ctx, p, nil), p).Error)
		}
	}
	p, err := NewPipeline(conf)
	require.NoError(t, err)
	assert.NoError(t, engine.Run(NewDataContext(context.Background(), p, nil), p).Error)
	assert.Equal(t, 2, calls)
}

func TestRiverEngine_InvalidSchedule(t *testing.T) {
	engine := NewRiverEngine()
	defer engine.Destroy()
	err := engine.Schedule("invalid", starriver.PipelineConf{}, nil)
	require.Error(t, err)
	assert.Empty(t, engine.cronClient.Entries())
}
