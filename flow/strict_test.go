package flow

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadStrict_NestedFields(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{"pipline":[]}`, "pipline"},
		{`{"pipeline":[{"task":"a","name":"Template","config":{"timeot":"1s"}}]}`, "timeot"},
		{`{"pipeline":[{"task":"a","name":"Template","config":{"params":[{"type":"mapping","mapping":{"k":{"varible":"x"}}}]}}]}`, "varible"},
		{`{"pipeline":[{"task":"a","name":"Template","config":{"params":[{"type":"complex","complex":[{"litral":2}]}]}}]}`, "litral"},
		{`{"pipeline":[{"task":"a","name":"Loop","config":{"params":[{"name":"PipelineConf","type":"literal","literal":{"pipeline":[{"depens":[]}]}}]}}]}`, "depens"},
		{`{"pipeline":[{"task":"a","name":"SubPipeline","config":{"params":[{"name":"PipelineConf","type":"literal","literal":{"timout":0}}]}}]}`, "timout"},
		{`{"pipeline":[{"depends":[{"condition":{"operatr":"=="}}]}]}`, "operatr"},
	} {
		_, err := LoadPipelineByJsonStrict(tc.raw)
		assert.ErrorContains(t, err, tc.want)
		_, err = LoadPipelineByYamlStrict(tc.raw)
		assert.ErrorContains(t, err, tc.want)
	}
	_, err := LoadPipelineByJsonStrict(`{"pipeline":[], "pipeline":[]}`)
	assert.ErrorContains(t, err, "duplicate")
	_, err = LoadPipelineByYamlStrict("pipeline: []\n---\npipeline: []")
	assert.ErrorContains(t, err, "single")
	_, err = LoadPipelineByYaml("metadata: custom\npipeline: []")
	assert.NoError(t, err)
}

func TestLoad_RejectsUnknownDependencyFields(t *testing.T) {
	for _, raw := range []string{
		`{"pipeline":[{"depends":[{"task":"a","conditions":{"key":"approved","operator":"==","value":true}}]}]}`,
		`{"pipeline":[{"depends":[{"task":"a","condition":{"key":"a","operatr":"==","value":true}}]}]}`,
		`{"pipeline":[{"depends":[{"task":"a","condition":{"key":"a","operator":"==","type":"!=","value":true}}]}]}`,
	} {
		_, err := LoadPipelineByJson(raw)
		assert.Error(t, err)
		_, err = LoadPipelineByYaml(raw)
		assert.Error(t, err)
	}
}

func TestLoadStrict_AllowsUserDataAndAliases(t *testing.T) {
	const raw = `{"timeout":"1s","env":{"own":1},"pipeline":[{"task":"a","name":"@any"},{"task":"b","name":"Template","config":{"params":[{"name":"Template","type":"literal","literal":{"custom":42}}]},"depends":[{"task":"a","condition":{"key":"id","type":"==","value":9007199254740993},"properties":{"id":9007199254740993}}]}]}`
	conf, err := LoadPipelineByJsonStrict(raw)
	require.NoError(t, err)
	assert.Equal(t, json.Number("9007199254740993"), conf.Pipeline[1].Depends[0].Condition.Value)
	_, err = LoadPipelineByYamlStrict(raw)
	require.NoError(t, err)
	for _, path := range []string{"../sample/demo.yml", "../sample/loop.yml"} {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		pc, err := LoadPipelineByYamlStrict(string(data))
		require.NoError(t, err)
		_, err = NewPipeline(*pc)
		require.NoError(t, err)
	}
}
