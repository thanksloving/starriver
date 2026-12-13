package helper

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParameterNew_Independent(t *testing.T) {
	type input struct{ Value int }
	skeleton := NewSkeletonWithParameter("test", &input{})
	skeleton.ParameterNew().(*input).Value = 5
	assert.Zero(t, skeleton.ParameterNew().(*input).Value)
}
