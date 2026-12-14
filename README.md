# StarRiver

[English](README.md) | [日本語](README.ja.md) | [简体中文](README.zh-CN.md)

StarRiver is a Go SDK for building and running workflows as directed acyclic graphs (DAGs). Define a workflow in YAML, JSON, or Go, combine built-in and custom tasks, and execute independent tasks concurrently.

## Features

- DAG validation and dependency-based scheduling
- Conditional edges, `@any` joins, and `@not` fallback nodes
- Per-pipeline concurrency limits, task timeouts, cancellation, and snapshots
- Custom components with typed parameters and outputs
- Bounded iteration with `Loop` and nested workflows with `SubPipeline`
- Snapshot-based resume for blocked workflows

Cycles are rejected. Use `Loop` for finite iteration and `SubPipeline` for a reusable nested DAG.

## Requirements

Go 1.21.5 or later. Run commands from the repository root.

```sh
go build ./...
go test ./...
go run ./sample -config sample/loop.yml
```

The loop example is offline. The default `sample/demo.yml` calls an external ChatGPT-compatible API and needs a valid token.

## Run a workflow

```go
package main

import (
    "context"
    "fmt"
    "os"

    "github.com/thanksloving/starriver/flow"
)

func main() {
    raw, err := os.ReadFile("sample/loop.yml")
    if err != nil { panic(err) }

    conf, err := flow.LoadPipelineByYaml(string(raw))
    if err != nil { panic(err) }

    pipeline, err := flow.NewPipeline(*conf)
    if err != nil { panic(err) }

    dataContext := flow.NewDataContext(context.Background(), pipeline, nil)
    engine := flow.NewRiverEngine()
    defer engine.Destroy()

    result := engine.Run(dataContext, pipeline)
    if result.Error != nil { panic(result.Error) }
    fmt.Printf("status=%s data=%v\n", result.Status, result.Data)
}
```

Use `flow.LoadPipelineByJson` for JSON. Create a new pipeline and data context for each independent run. A `RiverEngine` can be reused. A completed pipeline instance cannot be run again.

## Workflow model

`LoadProfile` and `CheckPremium` below are illustrative custom components that must be registered before use.

A pipeline has a single root and unique task IDs. Independent branches can share a root task, commonly `@any` with no dependencies. Every task runs after its dependencies finish. Ordinary tasks require every dependency and its condition to pass.

```yaml
name: account_check
concurrency: 8
timeout: 30s
result: [decision]
pipeline:
  - task: start
    name: "@any"

  - task: profile
    name: LoadProfile
    depends:
      - task: start

  - task: premium
    name: CheckPremium
    depends:
      - task: profile
        condition:
          key: user_level
          operator: in
          value: [C4, C5]
        properties:
          source: workflow
```


Conditions support `in`, `==`, `!=`, `>`, `<`, `>=`, and `<=`. The legacy key `type` is accepted as an alias for `operator`. `in` requires a list. Numeric values compare by value across Go and JSON number types. Equality keeps strings distinct from numbers.

Each task reads data in this order:

1. Properties on its incoming edges
2. Outputs from its upstream tasks
3. The shared data context

If multiple upstream tasks provide the same key, the first task ID in lexical order wins. Avoid concurrent writes to the same shared key unless dependencies define the intended ordering. Pipeline results first look for requested keys among leaf task outputs, then in shared data.

## Branches and task options

| Setting | Behavior |
| --- | --- |
| `@any` | Passes when at least one dependency passes. If all fail, the failures remain visible. |
| `@not` | Requires exactly one dependency and passes only when that task fails. A skipped, unmatched, or blocked dependency does not trigger it. |
| `skip_execution` | When dependencies pass, skips the component and lets downstream tasks proceed. |
| `always_pass` | A failed task allows downstream tasks to proceed. Its failure remains in task state. A blocked task still needs resume. |
| `abort_if_error` | Cancels the pipeline after an error-level failure. |
| `timeout` | Sets a pipeline or task deadline. Task timeout overrides the component default and remains bounded by the parent context. |

The default per-pipeline concurrency is 10. A component should observe `DataContext.Done()` and pass its context to external calls. Go cannot forcibly stop component code that ignores cancellation.

## Loops and nested workflows

`Loop` runs a child pipeline once per item in order. It accepts any slice or array, returns an ordered `Results` list, and exposes the current value as `loop_item` and its zero-based position as `loop_index`. `ItemKey` and `IndexKey` change those names. `MaxLoop` limits the number of iterations, with zero meaning no additional limit. `BreakOnError` defaults to true. When false, a failed iteration occupies a `nil` result slot.

`SubPipeline` runs one child pipeline and returns its configured result under `Result`. Both components accept an inline or Go-defined `PipelineConf` and optional `InputData`. Child workflows have their own data context and concurrency limit, inherit parent cancellation, and can be nested.

Example: `sample/loop.yml` extracts `a`, `b`, and `c`, then runs the child workflow for the first two items.

```sh
go run ./sample -config sample/loop.yml
```

A blocked child saves a checkpoint with the parent task. On resume, completed iterations remain complete and the blocked iteration continues. Keep the workflow definition and item order stable while resuming. Child checkpoints use JSON serialization.

## Blocked workflows and resume

A component can return `helper.NewBlockedResponse()` or `helper.NewBlockedDataResponse(data)` to request external intervention. Save the returned task state and data snapshot, then rebuild the pipeline when the external condition is ready.

```go
if result.Status == starriver.PipelineStatusBlocked {
    store := flow.NewSharedDataStore()
    if err := store.Unmarshal(result.Snapshot); err != nil { panic(err) }

    dataContext, resumed, err := flow.Rebuild(
        context.Background(), *conf, result.State, store, nil,
    )
    if err != nil { panic(err) }
    result = engine.Run(dataContext, resumed)
}
```

You may pass new initial data to `Rebuild` to override values in the restored shared store. Finished tasks are not executed again. The default JSON snapshot can restore dynamic numbers as `float64` and may lose precision for large integers. To change the codec, create a store with `flow.NewSharedDataStore(flow.WithCodec(codec))` and inject it with `flow.SetSharedDataStore(store)`.

## Write a component

A component implements `starriver.Executable`. Implement `WithParameters` when it needs configuration. `ParameterNew` must return a fresh pointer to a struct on every call.

```go
package example

import (
    "github.com/thanksloving/starriver"
    "github.com/thanksloving/starriver/helper"
    "github.com/thanksloving/starriver/registry"
)

type greeting struct{ helper.SkeletonWithParameter }
type greetingParams struct {
    Name string
    Prefix string `default:"Hello"`
}

func (g *greeting) Execute(dc starriver.DataContext, value interface{}) starriver.Response {
    p := value.(*greetingParams)
    return helper.NewSuccessDataResponse(map[string]interface{}{
        "line": p.Prefix + " " + p.Name,
    })
}

func init() {
    registry.Register("Greeting", "Create a greeting",
        func(id string) starriver.Executable {
            return &greeting{helper.NewSkeletonWithParameter(id, greetingParams{})}
        },
        registry.Input([]starriver.InputParam{{Key: "Name", Required: true}}),
        registry.Output(map[string]starriver.OutputValue{
            "line": {Desc: "Greeting text"},
        }),
    )
}
```

Register a component in the process before building a pipeline. An optional namespace can be set with `registry.Namespace("example")` and referenced by the task's `namespace` field. Parameter types are `literal`, `variable`, `complex` (array), and `mapping` (map). A required missing variable is an error. Optional hooks are `Before`, `After`, `OnSuccess`, and `OnFailure`; their signatures are defined in [`types.go`](types.go).

## Scheduling

`engine.CronRun(spec, conf, data)` schedules a new pipeline instance for each run. StarRiver uses a six-field cron expression that includes seconds. Call `engine.Destroy()` when the engine is no longer needed.

## Project layout

- `flow/` loads workflow definitions and exposes the engine API.
- `internal/core/` builds and runs pipelines.
- `internal/dag/` validates dependencies and schedules ready tasks.
- `repository/` contains built-in workflow components.
- `registry/` registers built-in and custom components.
- `sample/` contains runnable YAML examples.

The DAG implementation is adapted from [HashiCorp Terraform](https://github.com/hashicorp/terraform/tree/main/internal/dag).
