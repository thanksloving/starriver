package main

import (
	"context"
	"encoding/json"
	"flag"
	"os"

	log "github.com/sirupsen/logrus"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/flow"
)

func main() {
	path := flag.String("config", "sample/demo.yml", "workflow YAML file")
	trace := flag.Bool("trace", false, "write one JSON workflow event per line to stdout")
	flag.Parse()
	config, err := os.ReadFile(*path)
	if err != nil {
		panic(err)
	}
	pc, err := flow.LoadPipelineByYamlStrict(string(config))
	if err != nil {
		panic(err)
	}
	sharedDataStore := flow.NewSharedDataStore()
	pipeline, err := flow.NewPipeline(*pc)
	if err != nil {
		panic(err)
	}
	dc := flow.NewDataContext(context.Background(), pipeline, map[string]interface{}{
		"question": "今天天气怎么样？",
		"answer":   "你瞎吗，为什么不自己看？",
	}, flow.SetSharedDataStore(sharedDataStore))
	var record starriver.Observer
	if *trace {
		encoder := json.NewEncoder(os.Stdout)
		record = func(event starriver.Event) {
			if err := encoder.Encode(event); err != nil {
				log.Errorf("write trace: %v", err)
			}
		}
	}
	engine := flow.NewRiverEngine(flow.SetEngineObserver(record))
	defer engine.Destroy()
	result := engine.Run(dc, pipeline)
	if result.Error != nil {
		log.Fatalf("pipeline failed: %v", result.Error)
	}
	log.Infof("Data=%+v, Status=%s, State=%+v", result.Data, result.Status, result.State)
}
