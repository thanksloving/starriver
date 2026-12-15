package registry

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thanksloving/starriver"
)

func TestCatalog_IsolatesMetadata(t *testing.T) {
	timeout := time.Second
	ns := "sample"
	inputs := []starriver.InputParam{{Key: "value", Options: []any{"keep"}}}
	outputs := map[string]starriver.OutputValue{"result": {Desc: "keep"}}
	Register("test", "first", nil, Namespace(ns), Input(inputs), Output(outputs), Timeout(&timeout))
	snapshot := Snapshot()
	timeout = 0
	inputs[0].Options[0] = "changed"
	delete(outputs, "result")
	c := GetComponent("test", &ns)
	require.NotNil(t, c)
	*c.Timeout = 0
	*c.Namespace = "changed"
	c.Input[0].Options[0] = "overwritten"
	delete(c.Output, "result")
	Register("test", "new", nil, Namespace(ns))
	original := snapshot.GetComponent("test", &ns)
	require.NotNil(t, original)
	assert.Equal(t, time.Second, *original.Timeout)
	assert.Equal(t, ns, *original.Namespace)
	assert.Equal(t, "keep", original.Input[0].Options[0])
	assert.Equal(t, "keep", original.Output["result"].Desc)
	assert.Equal(t, "new", GetComponent("test", &ns).Desc)
}
