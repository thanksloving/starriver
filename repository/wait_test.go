package repository

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/core"
)

func TestWait_CancelAndOverflow(t *testing.T) {
	var _ starriver.AfterExecute = (*Waiting)(nil)
	dc := core.NewDataContext(context.Background(), &mockPipeline{}, nil)
	dc.Stop()
	response := new(Waiting).Execute(dc, &WaitingParams{WaitingTime: "1d"})
	assert.ErrorIs(t, response.GetError(), context.Canceled)
	d, err := parseDuration("2d")
	assert.NoError(t, err)
	assert.Equal(t, 48*time.Hour, d)
	for _, invalid := range []string{"-1s", "xyz", "9999999999999999h", "99999999999999d"} {
		_, err := parseDuration(invalid)
		assert.Error(t, err)
	}
}
