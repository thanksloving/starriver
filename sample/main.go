package main

import (
	"context"
	"flag"
	"os"

	log "github.com/sirupsen/logrus"

	"github.com/thanksloving/starriver/flow"
)

func main() {
	path := flag.String("config", "sample/demo.yml", "workflow YAML file")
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
	engine := flow.NewRiverEngine()
	defer engine.Destroy()
	result := engine.Run(dc, pipeline)
	if result.Error != nil {
		log.Fatalf("pipeline failed: %v", result.Error)
	}
	log.Infof("Data=%+v, Status=%s, State=%+v", result.Data, result.Status, result.State)
}
