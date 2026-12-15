package core

import (
	"fmt"
	"reflect"

	"github.com/thanksloving/starriver"
)

// Validate static inputs before any predecessor can produce side effects.
// Only variable resolution and values derived from it require a running task.
func (p *plan) validateParams(task *starriver.Task, node starriver.Node, inputs []starriver.InputParam) error {
	params := task.Config.Params
	withParams, ok := node.(starriver.WithParameters)
	if !ok {
		if len(params) > 0 || len(inputs) > 0 {
			return fmt.Errorf("%s does not implement WithParameters", task.Name)
		}
		return nil
	}
	obj := reflect.ValueOf(withParams.ParameterNew())
	if obj.Kind() != reflect.Pointer || obj.IsNil() || obj.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("ParameterNew must return a non-nil struct pointer")
	}
	required := make(map[string]bool)
	for _, in := range inputs {
		required[in.Key] = in.Required
	}
	seen := make(map[string]bool)
	childParam := ""
	if container, ok := node.(ChildRunner); ok {
		childParam = container.ChildPipelineParameter()
	}
	for i := range params {
		param := &params[i]
		if seen[param.Name] {
			return fmt.Errorf("duplicate parameter %q", param.Name)
		}
		seen[param.Name] = true
		field := obj.Elem().FieldByName(param.Name)
		if !field.CanSet() {
			return fmt.Errorf("unknown parameter %q", param.Name)
		}
		param.Required = param.Required || required[param.Name]
		static, err := staticParam(*param)
		if err != nil {
			return fmt.Errorf("parameter %q: %w", param.Name, err)
		}
		if !static {
			continue
		}
		raw, err := (&assembleParam{id: task.ID}).getValue(nil, *param)
		if err != nil {
			return err
		}
		if raw == nil {
			continue
		}
		value := reflect.New(field.Type()).Elem()
		if err := assignParameter(value, raw); err != nil {
			return fmt.Errorf("parameter %q: %w", param.Name, err)
		}
		if childParam != "" && param.Name == childParam {
			child, ok := value.Interface().(starriver.PipelineConf)
			if !ok {
				return fmt.Errorf("invalid child pipeline parameter %q", childParam)
			}
			if len(child.Pipeline) > 0 && &child.Pipeline[0] == &p.definition.Pipeline[0] {
				return fmt.Errorf("recursive subpipeline nesting in task %q", task.ID)
			}
			nested, err := compile(child, p.catalog, p.depth+1, nil)
			if err != nil {
				return fmt.Errorf("child %q: %w", child.Name, err)
			}
			p.children[task.ID] = nested
			// Keep the typed definition so dispatch doesn't decode the same map again.
			param.Type = starriver.ParamTypeLiteral
			param.Literal = child
		}
	}
	for _, input := range inputs {
		if input.Required && !seen[input.Key] {
			return fmt.Errorf("missing required parameter %q", input.Key)
		}
	}
	return nil
}

func staticParam(p starriver.Param) (bool, error) {
	static := true
	switch p.Type {
	case starriver.ParamTypeLiteral:
		if p.Required && p.Literal == nil {
			return false, fmt.Errorf("required literal is nil")
		}
	case starriver.ParamTypeVariable:
		if p.Variable == "" {
			return false, fmt.Errorf("missing variable name")
		}
		return false, nil
	case starriver.ParamTypeComplex, starriver.ParamTypeMapping:
		for _, child := range p.Complex {
			known, err := staticParam(child)
			if err != nil {
				return false, err
			}
			static = static && known
		}
		for _, child := range p.Mapping {
			known, err := staticParam(child)
			if err != nil {
				return false, err
			}
			static = static && known
		}
	default:
		return false, fmt.Errorf("unsupported parameter type %q", p.Type)
	}
	return static, nil
}
