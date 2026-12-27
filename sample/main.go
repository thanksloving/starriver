package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	log "github.com/sirupsen/logrus"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/flow"
	"github.com/thanksloving/starriver/history"
	"github.com/thanksloving/starriver/visualize"
)

type options struct {
	config, html, dir, id           string
	trace, plan, resume, view, list bool
}

func main() {
	var o options
	flag.StringVar(&o.config, "config", "sample/demo.yml", "workflow YAML file")
	flag.BoolVar(&o.trace, "trace", false, "write one JSON workflow event per line to stdout")
	flag.StringVar(&o.html, "html", "", "save an offline interactive DAG report")
	flag.BoolVar(&o.plan, "plan", false, "preview the graph without executing it (requires -html)")
	flag.StringVar(&o.dir, "history", "", "local execution history directory")
	flag.StringVar(&o.id, "run-id", "", "unique run ID for -history")
	flag.BoolVar(&o.resume, "resume", false, "resume a blocked or interrupted run")
	flag.BoolVar(&o.view, "view", false, "read an existing run without executing it")
	flag.BoolVar(&o.list, "list", false, "list runs in -history as JSON")
	flag.Parse()
	if err := run(context.Background(), o, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func (o options) validate() error {
	if o.plan && (o.html == "" || o.trace || o.dir != "" || o.id != "" || o.view || o.list || o.resume) {
		return fmt.Errorf("use -plan with -config and -html only")
	}
	if o.list && (o.dir == "" || o.id != "" || o.trace || o.view || o.resume || o.html != "") {
		return fmt.Errorf("use -list with -history only")
	}
	if o.view && o.resume {
		return fmt.Errorf("-view and -resume are mutually exclusive")
	}
	if !o.list && (o.view || o.resume || o.id != "" || o.dir != "") && (o.dir == "" || o.id == "") {
		return fmt.Errorf("provide both -history and -run-id")
	}
	return nil
}

func run(ctx context.Context, o options, out io.Writer) error {
	if err := o.validate(); err != nil {
		return err
	}
	var store *history.Store
	var err error
	if o.dir != "" {
		store, err = history.Open(o.dir)
		if err != nil {
			return err
		}
	}
	encoder := json.NewEncoder(out)
	if o.list {
		list, err := store.List()
		if err != nil {
			return err
		}
		return encoder.Encode(list)
	}
	if o.view {
		record, err := store.Get(o.id)
		if err != nil {
			return err
		}
		if o.trace {
			for _, e := range record.Events {
				if err := encoder.Encode(e); err != nil {
					return err
				}
			}
		}
		log.Infof("Run=%s Status=%s State=%+v", record.ID, record.Status, record.State)
		return report(o.html, starriver.PipelineConf{}, record.Events)
	}
	data, err := os.ReadFile(o.config)
	if err != nil {
		return err
	}
	conf, err := flow.LoadPipelineByYamlStrict(string(data))
	if err != nil {
		return err
	}
	if o.plan {
		return report(o.html, *conf, nil)
	}
	var events []starriver.Event
	var traceErr error
	var observer starriver.Observer
	if o.trace || o.html != "" && store == nil {
		observer = func(e starriver.Event) {
			if o.trace && traceErr == nil {
				traceErr = encoder.Encode(e)
			}
			if o.html != "" && store == nil {
				events = append(events, e)
			}
		}
	}
	input := map[string]any{"question": "今天天气怎么样？", "answer": "你瞎吗，为什么不自己看？"}
	var result starriver.Result
	switch {
	case o.resume:
		result = store.Resume(ctx, o.id, *conf, nil, flow.SetObserver(observer))
	case store != nil:
		result = store.Run(ctx, o.id, *conf, input, flow.SetObserver(observer))
	default:
		p, err := flow.NewPipeline(*conf)
		if err != nil {
			return err
		}
		engine := flow.NewRiverEngine(flow.SetEngineObserver(observer))
		defer engine.Destroy()
		result = engine.Run(flow.NewDataContext(ctx, p, input), p)
	}
	if traceErr != nil {
		return traceErr
	}
	if result.Error != nil && result.State == nil {
		return result.Error
	}
	if o.html != "" && store != nil {
		record, err := store.Get(o.id)
		if err != nil {
			return err
		}
		events = record.Events
	}
	if err := report(o.html, *conf, events); err != nil {
		return err
	}
	if result.Error != nil {
		return result.Error
	}
	log.Infof("Data=%+v, Status=%s, State=%+v", result.Data, result.Status, result.State)
	return nil
}

func report(path string, conf starriver.PipelineConf, events []starriver.Event) error {
	if path == "" {
		return nil
	}
	var buf bytes.Buffer
	if err := visualize.WriteHTML(&buf, conf, events); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0600)
}
