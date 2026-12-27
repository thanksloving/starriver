package flow

import (
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/definition"
)

// LoadPipelineByYamlStrict checks field names throughout a workflow, including
// static Loop and SubPipeline definitions. Component-owned data stays open.
func LoadPipelineByYamlStrict(raw string) (*starriver.PipelineConf, error) {
	decoder := yaml.NewDecoder(strings.NewReader(raw))
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("expected a single workflow document")
	}
	if err := checkFields(tree, pipelineType, "$", ""); err != nil {
		return nil, err
	}
	return LoadPipelineByYaml(raw)
}

// LoadPipelineByJsonStrict is the JSON counterpart of LoadPipelineByYamlStrict.
func LoadPipelineByJsonStrict(raw string) (*starriver.PipelineConf, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	tree, err := readJSON(decoder)
	if err != nil {
		return nil, err
	}
	if err := checkFields(tree, pipelineType, "$", ""); err != nil {
		return nil, err
	}
	return LoadPipelineByJson(raw)
}

// json.Unmarshal silently merges duplicate object keys. Inspect tokens before
// that information is lost, including keys inside nested configuration.
func readJSON(d *json.Decoder) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		m := make(map[string]any)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, fmt.Errorf("expected field name")
			}
			if _, found := m[name]; found {
				return nil, fmt.Errorf("duplicate field %q", name)
			}
			m[name], err = readJSON(d)
			if err != nil {
				return nil, err
			}
		}
		_, err = d.Token()
		return m, err
	case json.Delim('['):
		var list []any
		for d.More() {
			value, err := readJSON(d)
			if err != nil {
				return nil, err
			}
			list = append(list, value)
		}
		_, err = d.Token()
		return list, err
	default:
		return token, nil
	}
}

var (
	pipelineType  = reflect.TypeOf(starriver.PipelineConf{})
	taskType      = reflect.TypeOf(starriver.Task{})
	paramType     = reflect.TypeOf(starriver.Param{})
	conditionType = reflect.TypeOf(starriver.Condition{})
)

// The wire types use the same tags for YAML and JSON. Checking the raw tree
// also covers fields decoded by custom unmarshallers and interface literals.
func checkFields(raw any, typ reflect.Type, path, component string) error {
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if raw == nil {
		if typ == pipelineType {
			return fmt.Errorf("%s: expected workflow definition", path)
		}
		return nil
	}
	switch typ.Kind() {
	case reflect.Int:
		// Validate counts before a nested YAML literal is converted to JSON,
		// where a value like 1.0 would be indistinguishable from the integer 1.
		switch n := raw.(type) {
		case int:
			return nil
		case json.Number:
			if _, err := n.Int64(); err == nil {
				return nil
			}
		}
		return fmt.Errorf("%s: expected an integer", path)
	case reflect.Slice:
		items, _ := raw.([]any)
		for i, item := range items {
			if err := checkFields(item, typ.Elem(), fmt.Sprintf("%s[%d]", path, i), component); err != nil {
				return err
			}
		}
	case reflect.Map:
		if typ.Elem().Kind() == reflect.Interface {
			return nil
		}
		entries, _ := raw.(map[string]any)
		for k, v := range entries {
			if err := checkFields(v, typ.Elem(), path+"."+k, component); err != nil {
				return err
			}
		}
	case reflect.Struct:
		obj, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: expected object with string keys", path)
		}
		if typ == taskType {
			component, _ = obj["name"].(string)
		}
		for key, value := range obj {
			if typ == conditionType && key == "type" {
				continue
			}
			var field reflect.Type
			for i := 0; i < typ.NumField(); i++ {
				f := typ.Field(i)
				name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				if name == key {
					field = f.Type
					break
				}
			}
			if field == nil {
				return fmt.Errorf("%s: unknown field %q", path, key)
			}
			if typ == paramType && key == "literal" && definition.IsChildParameter(component, obj["name"]) {
				field = pipelineType
			}
			if err := checkFields(value, field, path+"."+key, component); err != nil {
				return err
			}
		}
	}
	return nil
}
