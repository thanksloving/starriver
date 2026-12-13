package repository

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/thanksloving/starriver/internal/core"
)

func TestReShareDataNode_Swap(t *testing.T) {
	dc := core.NewDataContext(context.Background(), &mockPipeline{}, map[string]any{"a": 1, "b": 2})
	defer dc.Release()
	node := new(ReShareDataNode)
	resp := node.Execute(dc, &restoreData{Data: map[string]any{"a": "b", "b": "a"}})
	assert.True(t, resp.IsPass())
	a, _ := dc.Get("a")
	b, _ := dc.Get("b")
	assert.Equal(t, 2, a)
	assert.Equal(t, 1, b)
	resp = node.Execute(dc, &restoreData{Data: map[string]any{"a": "x", "b": "x"}})
	assert.Error(t, resp.GetError())
}
