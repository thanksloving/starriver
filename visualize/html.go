package visualize

import (
	"embed"
	"html/template"
	"io"

	"github.com/thanksloving/starriver"
)

//go:embed report.html report.css report.js
var assets embed.FS

var page = template.Must(template.ParseFS(assets, "report.html", "report.css", "report.js"))

// WriteHTML renders a workflow plan (no events) or one trace, including
// all its resumptions. For events carrying topology the configuration can
// be empty. The generated file needs no network connection or build step.
func WriteHTML(w io.Writer, conf starriver.PipelineConf, events []starriver.Event) error {
	root, err := build(conf, events)
	if err != nil {
		return err
	}
	if err := root.layout(); err != nil {
		return err
	}
	return page.Execute(w, root)
}
