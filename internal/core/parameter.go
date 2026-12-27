package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"

	"gopkg.in/yaml.v3"

	"github.com/thanksloving/starriver"
)

type assembleParam struct {
	id string
}

func (ap *assembleParam) prepareParameter(dataContext starriver.DataContext, paramConfigs starriver.Params, paramObj interface{}) (param interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("prepare parameter error, %v", r)
		}
	}()
	v, err := parameterFields(paramObj)
	if err != nil {
		return nil, fmt.Errorf("task %q: %w", ap.id, err)
	}
	for _, config := range paramConfigs {
		if err := ap.bind(dataContext, v, config); err != nil {
			return nil, fmt.Errorf("task %q: %w", ap.id, err)
		}
	}
	return paramObj, nil
}

// Validation and dispatch use the same defaults, field lookup and conversion.
func parameterFields(obj any) (reflect.Value, error) {
	v := reflect.ValueOf(obj)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return reflect.Value{}, fmt.Errorf("ParameterNew must return a non-nil struct pointer")
	}
	return v.Elem(), applyDefaults(v.Elem())
}

func (ap *assembleParam) bind(dc starriver.DataContext, fields reflect.Value, config starriver.Param) error {
	field := fields.FieldByName(config.Name)
	if !field.CanSet() {
		return fmt.Errorf("unknown parameter %q", config.Name)
	}
	value, err := ap.getValue(dc, config)
	if err != nil || value == nil {
		return err
	}
	if err := assignParameter(field, value); err != nil {
		return fmt.Errorf("parameter %q: %w", config.Name, err)
	}
	return nil
}

// Only visit tagged fields and nested values. Untagged pointers such as
// PipelineConf.Timeout must be left alone.
func applyDefaults(v reflect.Value) error {
	for i := 0; i < v.NumField(); i++ {
		field := v.Field(i)
		if !field.CanSet() {
			continue
		}
		def, ok := v.Type().Field(i).Tag.Lookup("default")
		if ok && field.IsZero() {
			if field.Kind() == reflect.String {
				field.SetString(def)
			} else if err := yaml.Unmarshal([]byte(def), field.Addr().Interface()); err != nil {
				return fmt.Errorf("default for %s: %w", v.Type().Field(i).Name, err)
			}
		}
		if field.Kind() == reflect.Struct {
			if err := applyDefaults(field); err != nil {
				return err
			}
		}
	}
	return nil
}

func assignParameter(field reflect.Value, value any) error {
	src := reflect.ValueOf(value)
	if src.Type().AssignableTo(field.Type()) {
		field.Set(src)
		return nil
	}
	if src.Kind() == reflect.Pointer && !src.IsNil() && src.Elem().Type().AssignableTo(field.Type()) {
		field.Set(src.Elem())
		return nil
	}
	if (src.Kind() == reflect.Slice || src.Kind() == reflect.Array) && field.Type() == reflect.TypeOf([]any{}) {
		items := make([]any, src.Len())
		for i := range items {
			items[i] = src.Index(i).Interface()
		}
		field.Set(reflect.ValueOf(items))
		return nil
	}
	// Decode maps into typed configurations and reject fractional or overflowing
	// integers instead of silently truncating them with reflect.Convert.
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(field.Addr().Interface())
}

func (ap *assembleParam) getValue(dataContext starriver.DataContext, paramConfig starriver.Param) (val interface{}, err error) {
	switch paramConfig.Type {
	case starriver.ParamTypeVariable:
		var ok bool
		if val, ok = dataContext.Get(paramConfig.Variable); !ok && paramConfig.Required {
			err = fmt.Errorf("[PrepareParameter]id=%q get %q failed", ap.id, paramConfig.Variable)
		}
	case starriver.ParamTypeLiteral:
		val = paramConfig.Literal
	case starriver.ParamTypeComplex:
		val = make([]interface{}, len(paramConfig.Complex))
		for idx, item := range paramConfig.Complex {
			if v, e := ap.getValue(dataContext, item); e != nil {
				return nil, e
			} else {
				val.([]interface{})[idx] = v
			}
		}
	case starriver.ParamTypeMapping:
		val = make(map[string]interface{})
		for key, param := range paramConfig.Mapping {
			if v, e := ap.getValue(dataContext, param); e != nil {
				return nil, e
			} else {
				val.(map[string]interface{})[key] = v
			}
		}
	default:
		return nil, fmt.Errorf("task %q: unsupported parameter type %q", ap.id, paramConfig.Type)
	}
	if err == nil && paramConfig.Required && val == nil {
		err = fmt.Errorf("task %q: missing required parameter %q", ap.id, paramConfig.Name)
	}
	return val, err
}
