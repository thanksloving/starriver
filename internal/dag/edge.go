package dag

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"

	"github.com/spf13/cast"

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
		Match(ctx starriver.DataContext) bool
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

func (c *conditionEdge) Match(dc starriver.DataContext) bool {
	val, ok := dc.Get(c.key)
	if !ok {
		dc.Errorf("condition eval fail, key=%v not exist", c.key)
		return false
	}
	switch c.operator {
	case starriver.ConditionEQ:
		return conditionEqual(val, c.value)
	case starriver.ConditionNE:
		return !conditionEqual(val, c.value)
	case starriver.ConditionIn:
		s := reflect.ValueOf(c.value)
		if s.Kind() != reflect.Slice {
			return false
		}
		for i := 0; i < s.Len(); i++ {
			if conditionEqual(val, s.Index(i).Interface()) {
				return true
			}
		}
		return false
	case starriver.ConditionGT, starriver.ConditionLT, starriver.ConditionGE, starriver.ConditionLE:
		result, err := compareNumberValue(val, c.value, c.operator)
		if err != nil {
			dc.Errorf("condition eval error, source=%v, target=%v, cause:%v", val, c.value, err)
			return false
		}
		return result
	}
	return false
}

func conditionEqual(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	x, y := number(a), number(b)
	return x != nil && y != nil && x.Cmp(y) == 0
}

// Compare YAML ints, JSON floats and typed task outputs without rounding
// large integers to float64. Strings and booleans stay distinct for equality.
func number(value any) *big.Float {
	if n, ok := value.(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return new(big.Float).SetInt64(i)
		}
		if u, err := strconv.ParseUint(n.String(), 10, 64); err == nil {
			return new(big.Float).SetUint64(u)
		}
		if f, err := n.Float64(); err == nil {
			return big.NewFloat(f)
		}
		return nil
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return new(big.Float).SetInt64(v.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return new(big.Float).SetUint64(v.Uint())
	case reflect.Float32, reflect.Float64:
		if !math.IsNaN(v.Float()) {
			return big.NewFloat(v.Float())
		}
	}
	return nil
}

func compareNumberValue(source, target interface{}, operator starriver.ConditionOperator) (bool, error) {
	s, t := number(source), number(target)
	if s == nil || t == nil {
		// Retain numeric string support for ordered comparisons.
		a, err := cast.ToFloat64E(source)
		if err != nil {
			return false, err
		}
		b, err := cast.ToFloat64E(target)
		if err != nil {
			return false, err
		}
		s, t = number(a), number(b)
		if s == nil || t == nil {
			return false, fmt.Errorf("invalid numeric comparison")
		}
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
