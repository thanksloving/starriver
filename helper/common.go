package helper

import (
	"reflect"

	"github.com/thanksloving/starriver"
)

type (
	Skeleton interface {
		starriver.Executable
	}

	basicSkeleton struct {
		Id string
		Skeleton
	}

	SkeletonWithParameter interface {
		starriver.Executable
		starriver.WithParameters
	}

	identityWithParameters struct {
		basicSkeleton
		paramType reflect.Type
		starriver.WithParameters
	}
)

func (i *basicSkeleton) ID() string {
	return i.Id
}

func NewSkeleton(id string) Skeleton {
	return &basicSkeleton{Id: id}
}

func NewSkeletonWithParameter(id string, param interface{}) SkeletonWithParameter {
	paramType := reflect.TypeOf(param)
	if paramType != nil && paramType.Kind() == reflect.Pointer {
		paramType = paramType.Elem()
	}
	if paramType == nil || paramType.Kind() != reflect.Struct {
		panic("param must be struct or pointer to struct")
	}
	return &identityWithParameters{
		basicSkeleton: basicSkeleton{Id: id},
		paramType:     paramType,
	}
}

func (iwp *identityWithParameters) ParameterNew() interface{} {
	return reflect.New(iwp.paramType).Interface()
}
