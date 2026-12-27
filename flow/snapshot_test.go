package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

func nestedWorkflow(depth int) starriver.PipelineConf {
	body := strings.Repeat("x", 8192)
	registerTask("SnapshotPayload", func(dc starriver.DataContext) starriver.Response {
		if dc.Pipeline().GetTaskStatus("hold") == starriver.TaskStatusBlocked {
			saved, _ := dc.GetDependNodeValue("hold", "body")
			number, _ := dc.GetDependNodeValue("hold", "n")
			if saved != body || number != json.Number("9007199254740993.125") {
				return helper.NewErrorResponse(fmt.Errorf("lost child data"))
			}
			return helper.NewSuccessResponse()
		}
		return helper.NewBlockedDataResponse(map[string]any{"body": body, "n": json.Number("9007199254740993.125")})
	})
	pc := starriver.PipelineConf{Pipeline: []starriver.Task{{ID: "hold", Name: "SnapshotPayload"}}}
	for i := 0; i < depth; i++ {
		param := starriver.Param{Name: "PipelineConf", Type: starriver.ParamTypeLiteral, Literal: pc}
		pc = starriver.PipelineConf{Pipeline: []starriver.Task{{
			ID: "container", Name: "SubPipeline", Config: starriver.TaskConfigure{Params: starriver.Params{param}},
		}}}
	}
	return pc
}

func TestSnapshot_NestedJSONRoundTrip(t *testing.T) {
	const depth = 16
	pc := nestedWorkflow(depth)
	first := runWorkflow(t, pc)
	require.Equal(t, starriver.PipelineStatusBlocked, first.Status, "%v", first.Error)
	// Each container adds only its own metadata, with no recursive base64.
	assert.Less(t, len(first.Snapshot), 8192+(depth+1)*1024)
	r := resume(t, pc, first)
	require.NoError(t, r.Error)
	assert.Equal(t, starriver.PipelineStatusSuccess, r.Status)
}

func BenchmarkNestedSnapshot(b *testing.B) {
	for _, depth := range []int{0, 4, 8, 12, 16} {
		b.Run(fmt.Sprintf("depth_%d", depth), func(b *testing.B) {
			pc := nestedWorkflow(depth)
			var size int
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				p, err := NewPipeline(pc)
				if err != nil {
					b.Fatal(err)
				}
				r := p.Run(NewDataContext(context.Background(), p, nil))
				if r.Status != starriver.PipelineStatusBlocked {
					b.Fatal(r.Error)
				}
				size = len(r.Snapshot)
			}
			b.ReportMetric(float64(size), "snapshot-bytes")
		})
	}
}

// This fixture was written by the v1 checkpoint writer at 6f893c3.
// Generating it with the current writer would hide compatibility regressions.
func TestSnapshot_RestoreV1Child(t *testing.T) {
	registerTask("CompatPause", func(dc starriver.DataContext) starriver.Response {
		value, _ := dc.GetDependNodeValue("hold", "saved")
		return helper.NewSuccessDataResponse(map[string]any{"old": value})
	})
	pc := parseConfig(t, `result: [Result]
pipeline:
  - task: child
    name: SubPipeline
    config:
      params:
        - name: PipelineConf
          type: literal
          literal:
            result: [old]
            pipeline: [{task: hold, name: CompatPause}]
`)
	raw, err := os.ReadFile("testdata/child_v1.json")
	require.NoError(t, err)
	result := resume(t, pc, starriver.Result{
		Status:   starriver.PipelineStatusBlocked,
		State:    map[string]starriver.TaskStatus{"child": starriver.TaskStatusBlocked},
		Snapshot: raw,
	})
	require.NoError(t, result.Error)
	assert.Equal(t, map[string]any{"old": "v1-child"}, result.Data["Result"])
}
