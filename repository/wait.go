package repository

import (
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/registry"
)

type (
	Waiting struct {
		helper.SkeletonWithParameter
	}

	WaitingParams struct {
		WaitingTime string
	}
)

var _ starriver.Executable = (*Waiting)(nil)

func registerWait() {
	registry.Register("Wait", "暂停一段时间",
		func(id string) starriver.Executable {
			return &Waiting{helper.NewSkeletonWithParameter(id, &WaitingParams{})}
		},
		registry.Input([]starriver.InputParam{
			{
				Key:      "WaitingTime",
				Required: true,
				Desc:     "暂停时长，支持 d|h|m|s|ms，如 1h 表示一个小时",
			},
		}),
	)
}

func (w *Waiting) Before(ctx starriver.DataContext) {
	ctx.Debug("wait start")
}

func (w *Waiting) After(ctx starriver.DataContext, _ starriver.Response) {
	ctx.Debug("wait end")
}

func (w *Waiting) Execute(ctx starriver.DataContext, params interface{}) starriver.Response {
	p := params.(*WaitingParams)
	d, err := parseDuration(p.WaitingTime)
	if err != nil {
		return helper.NewErrorResponse(starriver.Permanent(err))
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return helper.NewErrorResponse(ctx.Err())
	}
	return helper.NewSuccessResponse()
}

var durationRE = regexp.MustCompile("^([0-9]+)(d|h|m|s|ms)$")

func parseDuration(durationStr string) (time.Duration, error) {
	matches := durationRE.FindStringSubmatch(durationStr)
	if len(matches) != 3 {
		return 0, fmt.Errorf("not a valid duration string: %q", durationStr)
	}
	if matches[2] != "d" {
		return time.ParseDuration(durationStr)
	}
	days, err := strconv.ParseUint(matches[1], 10, 64)
	const day = 24 * time.Hour
	if err != nil || days > uint64((1<<63-1)/day) {
		return 0, fmt.Errorf("duration overflows: %q", durationStr)
	}
	return time.Duration(days) * day, nil
}
