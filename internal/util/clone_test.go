package util

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCloneConfig_TypesAndCycles(t *testing.T) {
	type values []json.Number
	type config struct {
		Buckets map[string]values
		Pair    [2]*int
		Next    *config
	}
	n := 7
	original := &config{
		Buckets: map[string]values{"n": {"9007199254740993.125"}, "empty": nil},
		Pair:    [2]*int{&n, &n},
	}
	original.Next = original
	cloned := CloneConfig(original)
	require.NotSame(t, original, cloned)
	assert.Same(t, cloned, cloned.Next)
	assert.Same(t, cloned.Pair[0], cloned.Pair[1])
	assert.Nil(t, cloned.Buckets["empty"])
	*cloned.Pair[1] = 1
	cloned.Buckets["n"][0] = "0"
	assert.Equal(t, 7, n)
	assert.Equal(t, json.Number("9007199254740993.125"), original.Buckets["n"][0])
}

func TestCloneConfig_OpaqueAndNil(t *testing.T) {
	type service struct{ state int }
	client := &service{}
	var raw any
	assert.Nil(t, CloneConfig(raw))
	values := map[string]any{"client": client, "nil": nil, "list": []any{nil}}
	copy := CloneConfig(values)
	assert.Same(t, client, copy["client"])
	assert.Contains(t, copy, "nil")
	assert.Nil(t, copy["list"].([]any)[0])
}
