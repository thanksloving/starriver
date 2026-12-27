package repository

import (
	"fmt"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/registry"
)

type (
	ReShareDataNode struct {
		helper.SkeletonWithParameter
	}

	restoreData struct {
		Data map[string]interface{}
	}
)

func registerReShareDataNode() {
	registry.Register("ReShareDataNode", "将指定的数据转存至共享工作区，数据可能是前置节点的输出，边的属性，也可能是已经存在于工作区的数据（更换 key 的场景）",
		func(id string) starriver.Executable {
			return &ReShareDataNode{helper.NewSkeletonWithParameter(id, restoreData{})}
		},
		registry.Input([]starriver.InputParam{
			{
				Key:      "Data",
				Required: true,
				Desc:     "需要转存的 key 以及工作区的新 key",
			},
		}),
	)
}

func (spd *ReShareDataNode) Execute(dc starriver.DataContext, params interface{}) starriver.Response {
	data := params.(*restoreData)
	updates := make(map[string]any, len(data.Data))
	for key, sharedKey := range data.Data {
		value, ok := dc.Get(key)
		if !ok {
			dc.Warnf("ShareData not exist, key=%q", key)
			continue
		}
		newKey, ok := sharedKey.(string)
		if !ok {
			dc.Warnf("ShareData destination for %q must be a string, got %T", key, sharedKey)
			continue
		}
		if _, exists := updates[newKey]; exists {
			return helper.NewErrorResponse(starriver.Permanent(fmt.Errorf("duplicate destination %q", newKey)))
		}
		updates[newKey] = value
	}
	for newKey, value := range updates {
		if dc.Set(newKey, value) {
			dc.Warnf("ShareData overwrote key %q", newKey)
		}
	}
	return helper.NewSuccessResponse()
}
