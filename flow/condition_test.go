package flow

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
)

type skippedResponse struct{ starriver.Response }

func (skippedResponse) GetStatus() starriver.TaskStatus { return starriver.TaskStatusSkipped }
func (skippedResponse) IsPass() bool                    { return false }

func TestCondition_SkippedResponseDoesNotActivateNot(t *testing.T) {
	registerTask("SkipPlugin", func(starriver.DataContext) starriver.Response {
		return skippedResponse{helper.NewSuccessResponse()}
	})
	result := runYAML(t, `
pipeline:
  - {task: skip, name: SkipPlugin}
  - {task: fallback, name: "@not", depends: [{task: skip}]}
`, nil)
	require.NoError(t, result.Error)
	assert.Equal(t, starriver.TaskStatusSkipped, result.State["fallback"])
}

type waitingStore struct{ starriver.SharedDataStore }

func (store waitingStore) Get(ctx context.Context, key string) (any, bool) {
	if key == "approved" {
		<-ctx.Done()
		return nil, false
	}
	return store.SharedDataStore.Get(ctx, key)
}

func TestCondition_DeadlineDuringRead(t *testing.T) {
	pc := parseConfig(t, `
timeout: 2s
pipeline:
  - {task: root, name: "@any"}
  - task: send
    name: "@any"
    config: {timeout: 10ms}
    depends: [{task: root, condition: {key: approved, operator: "==", value: true}}]
`)
	p := buildConfig(t, pc)
	result := p.Run(NewDataContext(context.Background(), p, nil, SetSharedDataStore(waitingStore{NewSharedDataStore()})))
	assert.ErrorIs(t, result.Error, context.DeadlineExceeded)
	assert.Equal(t, starriver.TaskStatusFailure, result.State["send"])
}

func TestCondition_ExactNumbers(t *testing.T) {
	for _, tc := range []struct {
		a, b, op string
		want     starriver.TaskStatus
	}{
		{"9007199254740992", "9007199254740993.0", "==", starriver.TaskStatusSkipped},
		{"18446744073709551617", "18446744073709551616", ">", starriver.TaskStatusSuccess},
		{"0.1", "0.10000000000000001", "!=", starriver.TaskStatusSuccess},
		{"0.1", "1e-1", "==", starriver.TaskStatusSuccess},
		{"0.1", "[0.10000000000000001]", "in", starriver.TaskStatusSkipped},
	} {
		pc, err := LoadPipelineByJson(`{"pipeline":[{"task":"root","name":"@any"},{"task":"check","name":"@any","depends":[{"task":"root","properties":{"n":` + tc.a + `},"condition":{"key":"n","operator":"` + tc.op + `","value":` + tc.b + `}}]}]}`)
		require.NoError(t, err)
		result := runWorkflow(t, *pc)
		require.NoError(t, result.Error)
		assert.Equal(t, tc.want, result.State["check"], "%s %s %s", tc.a, tc.op, tc.b)
	}
}

func TestCondition_MalformedNumber(t *testing.T) {
	r := runYAML(t, `
pipeline:
  - {task: root, name: "@any"}
  - {task: check, name: "@any", depends: [{task: root, condition: {key: n, operator: "==", value: 1}}]}
`, map[string]any{"n": json.Number("NaN")})
	assert.ErrorContains(t, r.Error, "number")
	assert.Equal(t, starriver.TaskStatusFailure, r.State["check"])
}
