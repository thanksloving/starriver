package visualize

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/flow"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/history"
	"github.com/thanksloving/starriver/registry"
)

func parallel(t *testing.T) starriver.PipelineConf {
	t.Helper()
	data, err := os.ReadFile("../sample/parallel.yml")
	require.NoError(t, err)
	pc, err := flow.LoadPipelineByYamlStrict(string(data))
	require.NoError(t, err)
	return *pc
}

func TestWriteHTML_StaticAndRecorded(t *testing.T) {
	pc := parallel(t)
	h, err := history.Open(t.TempDir())
	require.NoError(t, err)
	result := h.Run(context.Background(), "local-run", pc, nil)
	require.NoError(t, result.Error)
	record, err := h.Get("local-run")
	require.NoError(t, err)
	for _, tc := range []struct {
		name     string
		conf     starriver.PipelineConf
		events   []starriver.Event
		children int
	}{
		{"plan", pc, nil, 1},
		{"trace", pc, record.Events, 4},
		{"history", starriver.PipelineConf{}, record.Events, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			require.NoError(t, WriteHTML(&b, tc.conf, tc.events))
			html := b.String()
			assert.Contains(t, html, "Daily digest")
			assert.Contains(t, html, "City card")
			assert.Contains(t, html, "render_cards")
			assert.NotContains(t, html, "City highlights")
			assert.NotContains(t, html, "Osaka")
			assert.NotContains(t, html, "local-run")
			assert.NotContains(t, html, "<script src=")
			assert.NotContains(t, html, "ZgotmplZ")
			g, err := build(tc.conf, tc.events)
			require.NoError(t, err)
			require.NoError(t, g.layout())
			assert.Equal(t, 3, g.Columns)
			assert.Equal(t, 3, g.Rows)
			require.Len(t, g.byID["render_cards"].Children, tc.children)
			if len(tc.events) == 0 {
				return
			}
			assert.Equal(t, "skipped", g.byID["no_matches"].Status)
			assert.Equal(t, "success", g.byID["collect"].Status)
			assert.Positive(t, g.Duration)
			for i, child := range g.byID["render_cards"].Children {
				assert.Equal(t, i+1, child.Iteration)
				assert.Positive(t, child.Duration)
				assert.Equal(t, 1, child.byID["format"].Column)
				assert.Equal(t, "success", child.byID["format"].Status)
			}
		})
	}
}

func TestWriteHTML_EscapesNamesAndOmitsSecrets(t *testing.T) {
	untrusted := "x</script><script>alert(1)</script>\n\"&"
	conf := starriver.PipelineConf{
		Name:     untrusted,
		Pipeline: []starriver.Task{{Name: "TestNode", ID: untrusted}},
		Env:      map[string]any{"private": "private-env"},
	}
	p, err := flow.NewPipeline(conf)
	require.NoError(t, err)
	var events []starriver.Event
	obs := func(e starriver.Event) {
		if e.Error != "" {
			e.Error = "private-error"
		}
		events = append(events, e)
	}
	r := p.Run(flow.NewDataContext(context.Background(), p, map[string]any{"key": "private-input"}, flow.SetObserver(obs)))
	require.Error(t, r.Error)
	var b bytes.Buffer
	require.NoError(t, WriteHTML(&b, conf, events))
	html := b.String()
	assert.Equal(t, 1, strings.Count(html, "</script>"))
	assert.NotContains(t, html, "private-")
	assert.NotContains(t, html, untrusted)
	assert.Contains(t, html, `\u003c/script\u003e`)
	assert.Contains(t, html, `"Status":"failure"`)
}

type pause struct {
	helper.Skeleton
}

func (p pause) Execute(dc starriver.DataContext, _ any) starriver.Response {
	if _, ok := dc.Get("resume"); !ok {
		if starriver.Attempt(dc) == 1 {
			return helper.NewErrorResponse(errors.New("try later"))
		}
		return helper.NewBlockedResponse()
	}
	return helper.NewSuccessResponse()
}

func TestReport_RetryAndResume(t *testing.T) {
	registry.Register("ReportPause", "", func(id string) starriver.Executable { return pause{helper.NewSkeleton(id)} })
	pc, err := flow.LoadPipelineByYamlStrict(`
name: segments
pipeline:
  - task: done
    name: "@any"
  - task: pause
    name: ReportPause
    depends: [{task: done}]
    config: {retry: {max_retries: 1, initial_delay: 1ms}}
`)
	require.NoError(t, err)
	h, err := history.Open(t.TempDir())
	require.NoError(t, err)
	r := h.Run(context.Background(), "segments", *pc, nil)
	require.Equal(t, starriver.PipelineStatusBlocked, r.Status, "%v", r.Error)
	r = h.Resume(context.Background(), "segments", *pc, map[string]any{"resume": true})
	require.NoError(t, r.Error)
	rec, err := h.Get("segments")
	require.NoError(t, err)
	g, err := build(*pc, rec.Events)
	require.NoError(t, err)
	assert.Equal(t, 2, g.Sessions)
	assert.Equal(t, "success", g.Status)
	assert.Len(t, g.byID["done"].Attempts, 1)
	n := g.byID["pause"]
	require.Len(t, n.Attempts, 3)
	assert.Equal(t, 1, n.Retries)
	assert.Positive(t, n.Attempts[0].RetryDelay)
	assert.Equal(t, "blocked", n.Attempts[1].Status)
	assert.Equal(t, 2, n.Attempts[2].Number)
	assert.Equal(t, "success", n.Status)
	require.NoError(t, WriteHTML(io.Discard, *pc, rec.Events))
}

func TestReport_ValidationAndStableLayout(t *testing.T) {
	var conf starriver.PipelineConf
	require.NoError(t, json.Unmarshal([]byte(`{"pipeline":[{"task":"end","name":"@any","depends":[{"task":"start"}]},{"task":"start","name":"@any"}]}`), &conf))
	g, err := build(conf, nil)
	require.NoError(t, err)
	require.NoError(t, g.layout())
	assert.Equal(t, 1, g.byID["end"].Column)
	assert.Equal(t, 0, g.byID["start"].Column)
	conf.Pipeline[1].Depends = []starriver.Depend{{ID: "end"}}
	assert.ErrorContains(t, WriteHTML(io.Discard, conf, nil), "cycle")
	conf.Pipeline[1].Depends = []starriver.Depend{{ID: "missing"}}
	assert.ErrorContains(t, WriteHTML(io.Discard, conf, nil), "unknown dependency")
	assert.Error(t, WriteHTML(io.Discard, conf, []starriver.Event{{Kind: starriver.EventTaskStarted, TraceContext: starriver.TraceContext{SpanID: "orphan"}}}))
}
