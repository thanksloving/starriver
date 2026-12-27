package registry

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/internal/dag"
	"github.com/thanksloving/starriver/internal/util"
)

type (
	ExecutableFunc func(id string) starriver.Executable

	nodeFunc func(string) starriver.Node

	registry struct {
		lock         sync.RWMutex
		builtinNodes map[string]nodeFunc
		catalog      Catalog
	}

	componentKey struct {
		name, namespace string
		scoped          bool
	}

	// Catalog is an immutable view of the factories available to one build.
	Catalog struct {
		components map[componentKey]*starriver.Component
	}

	RegisterOption func(*starriver.Component)
)

var (
	instance *registry
)

func Namespace(namespace string) RegisterOption {
	return func(component *starriver.Component) {
		component.Namespace = &namespace
	}
}

func Timeout(timeout *time.Duration) RegisterOption {
	return func(component *starriver.Component) {
		component.Timeout = timeout
	}
}

func Input(input []starriver.InputParam) RegisterOption {
	return func(component *starriver.Component) {
		component.Input = input
	}
}

func Output(output map[string]starriver.OutputValue) RegisterOption {
	return func(component *starriver.Component) {
		component.Output = output
	}
}

func init() {
	instance = &registry{
		builtinNodes: make(map[string]nodeFunc),
		catalog:      Catalog{components: make(map[componentKey]*starriver.Component)},
	}
	for _, nt := range []dag.NodeType{dag.NodeTypeNot, dag.NodeTypeAny} {
		instance.builtinNodes[string(nt)] = func(nt dag.NodeType) nodeFunc {
			return func(id string) starriver.Node {
				return dag.NewNode(id, nt)
			}
		}(nt)
	}
}

func Register(name, desc string, fn ExecutableFunc, options ...RegisterOption) {
	component := &starriver.Component{
		Name:     name,
		Desc:     desc,
		Executor: fn,
	}
	for _, option := range options {
		option(component)
	}
	component = cloneComponent(component)
	instance.lock.Lock()
	defer instance.lock.Unlock()
	next := maps.Clone(instance.catalog.components)
	next[key(component.Name, component.Namespace)] = component
	instance.catalog.components = next
}

func key(name string, namespace *string) componentKey {
	if namespace == nil {
		return componentKey{name: name}
	}
	return componentKey{name: name, namespace: *namespace, scoped: true}
}

func cloneComponent(c *starriver.Component) *starriver.Component {
	if c == nil {
		return nil
	}
	copy := *c
	if c.Timeout != nil {
		d := *c.Timeout
		copy.Timeout = &d
	}
	if c.Namespace != nil {
		ns := *c.Namespace
		copy.Namespace = &ns
	}
	copy.Output = maps.Clone(c.Output)
	copy.Input = slices.Clone(c.Input)
	for i := range copy.Input {
		copy.Input[i].Options = util.CloneConfig(c.Input[i].Options)
	}
	return &copy
}

// Snapshot pins registration choices for the lifetime of a workflow, including its children.
func Snapshot() Catalog {
	instance.lock.RLock()
	defer instance.lock.RUnlock()
	return instance.catalog
}

func (c Catalog) GetComponent(name string, namespace *string) *starriver.Component {
	return cloneComponent(c.components[key(name, namespace)])
}

func GetAllComponents() []*starriver.Component {
	catalog := Snapshot()
	components := make([]*starriver.Component, 0, len(catalog.components))
	for _, component := range catalog.components {
		components = append(components, cloneComponent(component))
	}
	return components
}

func GetComponent(name string, namespace *string) *starriver.Component {
	return Snapshot().GetComponent(name, namespace)
}

func NewBuiltinNode(id, name string) starriver.Node {
	if !strings.HasPrefix(name, starriver.BuiltinNodePrefix) {
		return nil
	}
	if nodeFunc := instance.builtinNodes[strings.ToLower(strings.TrimPrefix(name, starriver.BuiltinNodePrefix))]; nodeFunc != nil {
		return nodeFunc(id)
	}
	return nil
}
