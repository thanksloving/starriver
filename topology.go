package starriver

// Topology is the shareable structure of a pipeline. It deliberately
// excludes parameters, conditions' values, properties and workflow data.
type Topology struct {
	Tasks []TaskInfo `json:"tasks"`
}

type TaskInfo struct {
	ID        string       `json:"id"`
	Component string       `json:"component"`
	Depends   []Dependency `json:"depends,omitempty"`
}

type Dependency struct {
	ID          string `json:"id"`
	Conditional bool   `json:"conditional,omitempty"`
}

// Describe copies only the graph metadata from a definition.
func Describe(tasks []Task) *Topology {
	g := &Topology{Tasks: make([]TaskInfo, len(tasks))}
	for i, t := range tasks {
		info := TaskInfo{ID: t.ID, Component: t.Name}
		for _, dep := range t.Depends {
			info.Depends = append(info.Depends, Dependency{ID: dep.ID, Conditional: dep.Condition != nil})
		}
		g.Tasks[i] = info
	}
	return g
}
