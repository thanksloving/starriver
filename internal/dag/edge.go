package dag

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"

	"github.com/thanksloving/starriver"
)

// Edge represents an edge in the graph, with a source and target vertex.
type (
	Edge interface {
		GraphObject

		Source() Vertex
		Target() Vertex
		Properties() map[string]interface{}
		WithProperties(map[string]interface{}) Edge
	}

	IsConditionalEdge interface {
		Match(ctx starriver.DataContext) (bool, error)
	}

	// basicEdge is a basic implementation of Edge that has the source and
	// target vertex.
	basicEdge struct {
		S, T       Vertex
		properties map[string]interface{}
	}

	conditionEdge struct {
		basicEdge
		key      string
		value    interface{}
		operator starriver.ConditionOperator
	}
)

// BasicEdge returns an Edge implementation that simply tracks the source
// and target given as-is.
func BasicEdge(source, target Vertex) Edge {
	return &basicEdge{S: source, T: target}
}

// ConditionEdge return an Edge with Condition
func ConditionEdge(source, target Vertex, key string, value interface{}, operator starriver.ConditionOperator) Edge {
	return &conditionEdge{
		basicEdge: basicEdge{
			S: source, T: target,
		},
		key:      key,
		value:    value,
		operator: operator,
	}
}

// PropertyEdge return an Edge with Property
func PropertyEdge(source, target Vertex, properties map[string]interface{}) Edge {
	return &basicEdge{
		S: source, T: target,
		properties: properties,
	}
}

func (e *basicEdge) Source() Vertex {
	return e.S
}

func (e *basicEdge) Target() Vertex {
	return e.T
}

func (e *basicEdge) ID() string {
	return fmt.Sprintf("%q->%q", e.S.ID(), e.T.ID())
}

func (e *basicEdge) WithProperties(properties map[string]interface{}) Edge {
	if e.properties == nil {
		e.properties = properties
		return e
	}
	for k, v := range properties {
		e.properties[k] = v
	}
	return e
}

// Keep the conditional edge when chaining WithProperties.
func (c *conditionEdge) WithProperties(properties map[string]interface{}) Edge {
	c.basicEdge.WithProperties(properties)
	return c
}

func (c *conditionEdge) Match(dc starriver.DataContext) (bool, error) {
	val, ok := dc.Get(c.key)
	if !ok {
		return false, nil
	}
	switch c.operator {
	case starriver.ConditionEQ, starriver.ConditionNE:
		equal, err := conditionEqual(val, c.value)
		return equal == (c.operator == starriver.ConditionEQ), err
	case starriver.ConditionIn:
		s := reflect.ValueOf(c.value)
		if s.Kind() != reflect.Slice {
			return false, fmt.Errorf("in requires a list")
		}
		for i := 0; i < s.Len(); i++ {
			equal, err := conditionEqual(val, s.Index(i).Interface())
			if equal || err != nil {
				return equal, err
			}
		}
		return false, nil
	default:
		return compareNumberValue(val, c.value, c.operator)
	}
}

func conditionEqual(a, b any) (bool, error) {
	x, err := number(a, false)
	if err != nil {
		return false, err
	}
	y, err := number(b, false)
	if err != nil {
		return false, err
	}
	if x != nil && y != nil {
		return x.Cmp(y) == 0, nil
	}
	return reflect.DeepEqual(a, b), nil
}

// Compare decimal tokens directly, including exponents and integers outside
// uint64. Go floats use their shortest round-tripping decimal representation.
func number(value any, ordered bool) (*big.Rat, error) {
	var token string
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return new(big.Rat).SetInt64(v.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return new(big.Rat).SetUint64(v.Uint()), nil
	case reflect.Float32, reflect.Float64:
		if math.IsNaN(v.Float()) || math.IsInf(v.Float(), 0) {
			return nil, fmt.Errorf("non-finite number")
		}
		token = strconv.FormatFloat(v.Float(), 'g', -1, v.Type().Bits())
	case reflect.String:
		_, numeric := value.(json.Number)
		if !numeric && !ordered {
			return nil, nil
		}
		token = v.String()
		if !json.Valid([]byte(token)) || len(token) == 0 || (token[0] != '-' && (token[0] < '0' || token[0] > '9')) {
			return nil, fmt.Errorf("invalid number %q", token)
		}
	default:
		if !ordered {
			return nil, nil
		}
		return nil, fmt.Errorf("expected number, got %T", value)
	}
	n, ok := new(big.Rat).SetString(token)
	if !ok {
		return nil, fmt.Errorf("invalid number %q", token)
	}
	return n, nil
}

func compareNumberValue(source, target any, operator starriver.ConditionOperator) (bool, error) {
	s, err := number(source, true)
	if err != nil {
		return false, err
	}
	t, err := number(target, true)
	if err != nil {
		return false, err
	}
	cmp := s.Cmp(t)
	switch operator {
	case starriver.ConditionGT:
		return cmp > 0, nil
	case starriver.ConditionLT:
		return cmp < 0, nil
	case starriver.ConditionGE:
		return cmp >= 0, nil
	case starriver.ConditionLE:
		return cmp <= 0, nil
	default:
		return false, fmt.Errorf("%q not support", operator)
	}
}

func (e *basicEdge) Properties() map[string]interface{} {
	return e.properties
}
