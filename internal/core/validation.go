package core

import (
	"fmt"
	"math"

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
	fields, err := parameterFields(withParams.ParameterNew())
	if err != nil {
		return err
	}
	ap := assembleParam{id: task.ID}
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
		param.Required = param.Required || required[param.Name]
		static, err := staticParam(*param)
		if err != nil {
			return fmt.Errorf("parameter %q: %w", param.Name, err)
		}
		if !static {
			if !fields.FieldByName(param.Name).CanSet() {
				return fmt.Errorf("unknown parameter %q", param.Name)
			}
			continue
		}
		if err := ap.bind(nil, fields, *param); err != nil {
			return err
		}
		if childParam != "" && param.Name == childParam {
			child, ok := fields.FieldByName(childParam).Interface().(starriver.PipelineConf)
			if !ok {
				return fmt.Errorf("invalid child pipeline parameter %q", childParam)
			}
			if len(child.Pipeline) > 0 && &child.Pipeline[0] == &p.definition.Pipeline[0] {
				return fmt.Errorf("recursive subpipeline nesting in task %q", task.ID)
			}
			nested := p.children[task.ID]
			nested.compiled, err = nested.source.compile(child, nil)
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

func validateRetry(p *starriver.RetryPolicy) error {
	if p == nil {
		return nil
	}
	switch {
	case p.MaxRetries < 0:
		return fmt.Errorf("retry.max_retries must be non-negative")
	case p.MaxRetries == math.MaxInt:
		return fmt.Errorf("retry.max_retries plus the initial attempt overflows int")
	case p.InitialDelay < 0:
		return fmt.Errorf("retry.initial_delay must be non-negative")
	case p.MaxDelay < 0 || p.MaxDelay != 0 && p.MaxDelay < p.InitialDelay:
		return fmt.Errorf("retry.max_delay must be zero or at least initial_delay")
	case p.AttemptTimeout < 0:
		return fmt.Errorf("retry.attempt_timeout must be non-negative")
	}
	return nil
}
