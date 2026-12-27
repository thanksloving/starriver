package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/registry"
)

func TestRetry_ChatGPTStatus(t *testing.T) {
	for _, tc := range []struct {
		status                      int
		onlyTransient, retry, plain bool
	}{
		{status: http.StatusTooManyRequests, onlyTransient: true, retry: true},
		{status: http.StatusServiceUnavailable, onlyTransient: true, retry: true, plain: true},
		{status: http.StatusUnauthorized},
		{status: http.StatusBadRequest, plain: true},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					w.WriteHeader(tc.status)
					if tc.plain {
						fmt.Fprint(w, "upstream error")
					} else {
						fmt.Fprint(w, `{"error":{"message":"upstream error","type":"test"}}`)
					}
					return
				}
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
			}))
			defer server.Close()
			r := runYAML(t, fmt.Sprintf(`
result: [Answer]
pipeline:
  - task: lookup
    name: ChatGPT
    config:
      retry: {max_retries: 1, only_transient: %t}
      params:
        - {name: Token, type: literal, literal: fake}
        - {name: Question, type: literal, literal: test}
        - {name: ApiUrl, type: variable, variable: endpoint}
`, tc.onlyTransient), map[string]any{"endpoint": server.URL})
			if tc.retry {
				require.NoError(t, r.Error)
				assert.Equal(t, "ok", r.Data["Answer"])
				assert.EqualValues(t, 2, calls.Load())
			} else {
				assert.Error(t, r.Error)
				assert.EqualValues(t, 1, calls.Load())
			}
		})
	}
}

func TestRetry_InvalidBuiltInInputs(t *testing.T) {
	for name, params := range map[string]string{
		"RegExp":          `[{name: Expr, type: literal, literal: '['}, {name: Content, type: literal, literal: x}]`,
		"Wait":            `[{name: WaitingTime, type: literal, literal: invalid}]`,
		"Template":        `[{name: Template, type: literal, literal: '{{'}, {name: OutputKey, type: literal, literal: out}]`,
		"JsonPath":        `[{name: JsonString, type: literal, literal: '{'}]`,
		"ChatGPT":         `[{name: Token, type: literal, literal: ''}, {name: Question, type: literal, literal: x}]`,
		"ReShareDataNode": `[{name: Data, type: literal, literal: {one: out, two: out}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			r := runYAML(t, "pipeline: [{task: call, name: "+name+", config: {retry: {max_retries: 1}, params: "+params+"}}]", map[string]any{"one": 1, "two": 2})
			var classified starriver.RetryableError
			require.ErrorAs(t, r.Error, &classified)
			assert.False(t, classified.Retryable())
		})
	}
}

func TestRetry_StandaloneSubPipelineUsesParentCatalog(t *testing.T) {
	registerTask("DirectNestedTask", func(dc starriver.DataContext) starriver.Response {
		if starriver.Attempt(dc) == 1 {
			return helper.NewErrorResponse(errors.New("busy"))
		}
		return helper.NewSuccessDataResponse(map[string]any{"value": "ready"})
	})
	p := buildConfig(t, parseConfig(t, `pipeline: [{task: start, name: "@any"}]`))
	dc := NewDataContext(context.Background(), p, nil)
	defer dc.Release()
	registerTask("DirectNestedTask", func(starriver.DataContext) starriver.Response {
		return helper.NewFatalResponse(errors.New("used a different catalog"))
	})
	child := registry.GetComponent("SubPipeline", nil).Executor("standalone")
	param := child.(starriver.WithParameters).ParameterNew()
	require.NoError(t, json.Unmarshal([]byte(`{"pipeline_conf":{"result":["value"],"pipeline":[
	  {"task":"lookup","name":"DirectNestedTask","config":{"retry":{"max_retries":1}}}
	]}}`), param))
	resp := child.Execute(dc, param)
	require.NoError(t, resp.GetError())
	assert.Equal(t, map[string]any{"value": "ready"}, resp.GetData()["Result"])
}
