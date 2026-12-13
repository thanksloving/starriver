package core

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/thanksloving/starriver"
)

type dummyParam struct {
	Name string
	Age  int
}

func TestPrepareParameter_NilValue(t *testing.T) {
	p := &mockPipeline{}
	dc := NewDataContext(context.Background(), p, nil)
	ap := &assembleParam{id: "test"}

	// When a variable is not found and required is false, it returns nil.
	// Without the fix, this would panic.
	params := starriver.Params{
		{
			Name:     "Name",
			Type:     starriver.ParamTypeVariable,
			Variable: "not_exist",
			Required: false,
		},
		{
			Name:    "Age",
			Type:    starriver.ParamTypeLiteral,
			Literal: 18,
		},
	}

	obj := &dummyParam{}
	res, err := ap.prepareParameter(dc, params, obj)
	assert.NoError(t, err)
	assert.NotNil(t, res)

	resObj := res.(*dummyParam)
	assert.Equal(t, "", resObj.Name)
	assert.Equal(t, 18, resObj.Age)
}

func TestPrepareParameter_Decoding(t *testing.T) {
	type params struct {
		Limit  int `default:"5"`
		Items  []any
		Config starriver.PipelineConf
	}
	dc := NewDataContext(context.Background(), &mockPipeline{}, nil)
	defer dc.Release()
	ap := assembleParam{id: "bind"}
	var value params
	_, err := ap.prepareParameter(dc, starriver.Params{
		{Name: "Items", Type: starriver.ParamTypeLiteral, Literal: []int{2, 3}},
		{Name: "Config", Type: starriver.ParamTypeLiteral, Literal: &starriver.PipelineConf{Name: "child"}},
	}, &value)
	assert.NoError(t, err)
	assert.Equal(t, 5, value.Limit)
	assert.Equal(t, []any{2, 3}, value.Items)
	assert.Equal(t, "child", value.Config.Name)
	for _, param := range []starriver.Param{
		{Name: "Limit", Type: starriver.ParamTypeLiteral, Literal: 1.5},
		{Name: "Limit", Type: starriver.ParamTypeLiteral, Required: true},
		{Name: "Limit", Type: "invalid"},
		{Name: "Unknown", Type: starriver.ParamTypeLiteral, Literal: 1},
		{Name: "Items", Type: starriver.ParamTypeComplex, Complex: starriver.Params{{Type: starriver.ParamTypeVariable, Variable: "absent", Required: true}}},
	} {
		_, err := ap.prepareParameter(dc, starriver.Params{param}, &params{})
		assert.Error(t, err)
	}
}
