// Package definition holds shared rules for nested workflow definitions.
package definition

const (
	MaxChildDepth  = 32
	ChildParameter = "PipelineConf"
)

// IsChildParameter recognizes the built-in containers without running a
// registry factory during validation or offline visualization.
func IsChildParameter(component string, name any) bool {
	return name == ChildParameter && (component == "Loop" || component == "SubPipeline")
}
