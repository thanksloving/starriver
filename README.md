# StarRiver

[English](README.md) | [日本語](README.ja.md) | [简体中文](README.zh-CN.md)

StarRiver is a Go SDK for building and running workflows as directed acyclic graphs (DAGs). Define a workflow in YAML, JSON, or Go, combine built-in and custom tasks, and execute independent tasks concurrently.

## Features

- DAG validation and dependency-based scheduling
- Conditional edges, `@any` joins, and `@not` fallback nodes
- Per-pipeline concurrency limits, task timeouts, cancellation, and snapshots
- Custom components with typed parameters and outputs
- Ordered serial or parallel iteration with `Loop` and nested workflows with `SubPipeline`
- Local execution history, checkpoints and recovery after process restarts
- Task retries, optional OpenTelemetry tracing and metrics, and offline DAG reports

Cycles are rejected. Use `Loop` for finite iteration and `SubPipeline` for a reusable nested DAG.

## Requirements

Go 1.21.5 or later. Run commands from the repository root.

```sh
go build ./...
go test ./...
go run ./sample -config sample/loop.yml
```

The loop example is offline. The default `sample/demo.yml` calls an external ChatGPT-compatible API and needs a valid token.

## Explore a run offline

[Daily digest](sample/parallel.yml) fans out into conditional branches, renders four cards with two workers and joins the results. Open `run.html` in a browser to inspect dependencies, timings and attempts. Select `render_cards` to drill into each iteration.

```sh
go run ./sample -config sample/parallel.yml -plan -html plan.html
go run ./sample -config sample/parallel.yml -history .runs -run-id digest-1 -html run.html
go run ./sample -history .runs -list
go run ./sample -history .runs -run-id digest-1 -view -html replay.html
```

![Interactive graph of Daily digest with four loop iterations and one skipped branch](docs/explorer.png)

`-plan` previews the definition without invoking components. `-view` rebuilds the report from history without rerunning tasks or reading the YAML file. Use a fresh run ID for each new execution. Reports include task names, dependency links, statuses and durations. They omit inputs, outputs, condition values, request IDs and error text.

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

    conf, err := flow.LoadPipelineByYamlStrict(string(raw))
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

For JSON, use `flow.LoadPipelineByJsonStrict`. Both strict loaders reject unknown configuration fields, including those in literal `Loop` and `SubPipeline` definitions. User data in `env`, `properties` and ordinary literals can have arbitrary keys. The strict loaders also reject duplicate JSON keys and multiple YAML documents.

The original `LoadPipelineByYaml` and `LoadPipelineByJson` loaders still accept extra workflow metadata. All loaders reject unknown fields in dependencies, conditions and retry policies. This prevents a typo from bypassing a condition or broadening which errors trigger retries.

Create a new pipeline and data context for each independent run. A `RiverEngine` can be reused. A completed pipeline instance cannot be run again.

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


Conditions support `in`, `==`, `!=`, `>`, `<`, `>=`, and `<=`. The legacy key `type` is accepted as an alias for `operator`. `in` requires a list. JSON numbers retain decimal precision, including exponents and large integers. Equality keeps strings distinct from numbers. A missing key leaves the edge unmatched. A read timeout or invalid number fails the target task.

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
| `always_pass` | A business failure allows downstream tasks to proceed. Its failure remains in task state. A blocked task still needs resume. |
| `abort_if_error` | Cancels the pipeline after an error-level failure. |
| `timeout` | Sets a pipeline or task deadline. Task timeout overrides the component default and remains bounded by the parent context. |

`concurrency` defaults to 10. Running tasks count against both their own and their ancestors’ limits. A timed-out component holds its slot until it returns. Observe `dc.Done()` and pass the task context to external calls. Set a pipeline timeout to bound waits for busy slots.

## Task retries

Tasks run once by default. Set `config.retry` on an idempotent task to retry failures. This example allows four attempts in total, with waits of 200 ms, 400 ms and 500 ms.

```yaml
config:
  timeout: 6s
  retry:
    max_retries: 3
    initial_delay: 200ms
    max_delay: 500ms
    attempt_timeout: 1s
    only_transient: true
```

- `max_retries` counts additional attempts. Set it to zero to disable retries. The delay doubles from `initial_delay` (default zero) up to `max_delay` (zero means uncapped). Backoff releases execution capacity.
- `timeout` covers all attempts and waits in a run. `attempt_timeout` bounds one attempt, including the wait for capacity. A timed-out worker must exit before the executor can run again. If a component sets a shorter deadline with `dc.WithTimeout`, configure an outer deadline so the wait for that worker is bounded and the engine can retry.
- By default, an enabled policy retries ordinary component errors. `only_transient: true` limits retries to timeouts and errors marked with `starriver.Transient(err)` or `Retryable() bool` returning true. Use `starriver.Permanent(err)` to stop retries. Cancellation, fatal failures, invalid parameter bindings, panics and checkpoint errors never trigger a retry.
- `Loop` and `SubPipeline` pass the policy to their child tasks. An explicit child policy replaces the inherited one. A blocked task resumes at the same attempt number with its remaining retries. Changing the policy invalidates the existing checkpoint.

Use `starriver.Attempt(dc)` inside a component to read the one-based attempt number. Hooks run per attempt. Branches, `always_pass` and `abort_if_error` use the final outcome. Shared writes and external side effects are not rolled back. Use a stable idempotency key for operations such as payments.

## Loops and nested workflows

`Loop` runs a child pipeline once per item, serially by default. It accepts any slice or array, returns an ordered `Results` list, and exposes the current value as `loop_item` and its zero-based position as `loop_index`. `ItemKey` and `IndexKey` change those names. `MaxLoop` limits the number of iterations, with zero meaning no additional limit. `BreakOnError` defaults to true. When false, a failed iteration occupies a `nil` result slot.

Add `{name: Parallelism, type: literal, literal: 4}` to the Loop's `config.params` to run up to four iterations concurrently. The value must be a positive integer. Parent concurrency limits still apply. Results keep input order regardless of completion order. On the first unsuppressed error the loop cancels sibling iterations. With parallel execution, other items can finish while one is blocked. Resume restores only blocked items. Keep the same item order and use a worker that supports parallel checkpoints.

`SubPipeline` runs a child workflow and returns its declared output under `Result`. Both components accept `PipelineConf` and optional `InputData`. StarRiver validates static child definitions at build time, even for empty loops. Each iteration reuses the plan with fresh executors and a separate store. Nesting is limited to 32 levels.

Example: `sample/loop.yml` extracts `a`, `b`, and `c`, then runs the child workflow for the first two items.

```sh
go run ./sample -config sample/loop.yml
```

A blocked child saves a checkpoint with its parent. Resume with the same definition and item order to continue at the blocked item. Child setup and checkpoint errors stop the workflow even with `BreakOnError: false` or `always_pass: true`. Use `errors.Is` with `flow.ErrChildSetup` or `flow.ErrCheckpoint` to identify them. Child workflows inherit cancellation, logging and the built-in store’s codec. Use `flow.SetChildEventHandler(handler)` on the data context to observe child runs.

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

Pass overrides as initial data to `Rebuild`. It verifies task states and the workflow definition before resuming. Completed tasks and pending joins keep the edge decisions they have already made. Older snapshots with ambiguous skips or failures return `flow.ErrCheckpoint` through `errors.Is`. Store each state and snapshot together.

New checkpoints use version 2. The default JSON codec embeds nested snapshots directly. The reader accepts version 1. Upgrade every worker that can resume a workflow before routing version 2 snapshots to it. A fresh empty store cannot restore a workflow. Custom stores loading snapshots without version metadata must implement `HasLegacySnapshot() bool` and return true only after loading a legacy snapshot.

JSON configuration and the default snapshot codec preserve dynamic numbers as `json.Number`. Use `flow.NewSharedDataStore(flow.WithCodec(codec))` with `flow.SetSharedDataStore(store)` for another codec. Custom stores may implement `NewChildStore() starriver.SharedDataStore` to supply isolated child stores.

## Durable execution

Use the `history` and `visualize` packages under `github.com/thanksloving/starriver`. Here `ctx` is the caller context, `inputs` is a `map[string]any`, and `w` is an `io.Writer` for the report.

```go
store, err := history.Open(".runs")
if err != nil { panic(err) }
result := store.Run(ctx, "order-42", *conf, inputs)
if result.Error != nil { panic(result.Error) }
record, err := store.Get("order-42")
if err != nil { panic(err) }
if err := visualize.WriteHTML(w, *conf, record.Events); err != nil { panic(err) }
```

- `store.List()` returns summaries, most recently updated first. `Get` includes sessions, events, task states and final outputs. `Run` owns the request ID and uses the built-in JSON store.
- To recover a blocked or interrupted run, reopen the directory and call `store.Resume(ctx, "order-42", *conf, overrides)` with the same definition. The CLI equivalent uses `-config`, `-history`, `-run-id` and `-resume`. A crashed process leaves a `running` entry. The next session marks the earlier one `interrupted`. A lock rejects simultaneous writers.
- Progress is saved at task boundaries, including nested tasks. Retry counts and pending backoff deadlines survive a restart. An interrupted attempt may run again. Use idempotent side effects and JSON-serializable data. Use a private local directory with file locking and atomic rename. Files can contain inputs, outputs and error details. Synchronous checkpoint writes add I/O.

## Execution traces

Run the offline example to write one JSON event per line, or attach an observer to the engine in the example above. The Go snippet uses `fmt`, `github.com/thanksloving/starriver` and its `flow` package.

```sh
go run ./sample -config sample/loop.yml -trace > events.jsonl
```

```go
engine := flow.NewRiverEngine(flow.SetEngineObserver(func(e starriver.Event) {
    switch e.Kind {
    case starriver.EventRetryScheduled:
        fmt.Printf("task=%s failed_attempt=%d retry_in=%s\n", e.TaskID, e.Attempt, e.RetryDelay)
    case starriver.EventTaskFinished:
        fmt.Printf("trace=%s task=%s status=%s elapsed=%s\n", e.TraceID, e.TaskID, e.TaskStatus, e.Duration)
    }
}))
defer engine.Destroy()
```

- `SetEngineObserver` covers `Run` and `Schedule`. Pass `flow.SetObserver(fn)` to `NewDataContext` or `Rebuild` to override it for one run, including direct `pipeline.Run(dc)`. Use `flow.SetObserver(nil)` to opt out.
- Each pipeline, task and attempt emits a start and finish event. Task duration includes condition checks, retries and backoff. Attempt duration includes the wait for execution capacity. Tasks skipped by the scheduler have zero attempts. `retry.scheduled` records the failed attempt and planned delay. Cancellation can prevent the next attempt. JSON durations use nanoseconds.
- Match events by `SpanID` and follow `ParentSpanID` through loops and nested pipelines. Inside a component, `flow.TraceFromContext(dc.Context())` returns the current trace and a presence flag. The root `TraceID` defaults to the request ID and is preserved in observed checkpoints. A resumed run starts new spans and omits completed tasks.

Callbacks run serially within a workflow. The root run waits for delivery before returning. Keep callbacks short and synchronize state shared across runs. Events omit task inputs and outputs. Redact sensitive error messages before exporting them.

## OpenTelemetry

Use the engine and adapter from the same checkout. For local development, run `go work init . ./contrib/otel` in the repository root, or add the modules to your existing workspace. Test the adapter separately with `go -C contrib/otel test ./...`.

Import the optional [`github.com/thanksloving/starriver/contrib/otel`](contrib/otel) module. Supply your application's tracer and meter providers, or pass `nil` to use the corresponding global provider. The core engine has no OpenTelemetry dependency.

```go
adapter, err := otel.New(tracerProvider, meterProvider)
if err != nil { panic(err) }
dc := flow.NewDataContext(ctx, pipeline, nil, flow.SetTracer(adapter.Start))
result := pipeline.Run(dc)
```

Use `dc.Context()` for downstream requests. Pipeline, task and attempt spans inherit the incoming context. The adapter records `starriver.duration` in seconds and counts scheduled retries in `starriver.retries`. It classifies failures without recording raw error text. Pass the same `flow.SetTracer` option to `store.Run` or `store.Resume` to trace durable workflows.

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

Register components before building the pipeline. Each build captures the registered factories for its entire run. Use `registry.Namespace("example")` and the task’s `namespace` field to scope a name.

The builder copies configuration data. Each invocation receives a separate copy of literal maps and slices. Values read from the shared store, runtime handles and Go objects with private state can remain shared. Synchronize access to mutable shared values.

Parameters support `literal`, `variable`, `complex` (array) and `mapping` (map). The builder checks required inputs, duplicate names and literal types. Missing required variables fail at execution time. See [types.go](types.go) for the optional `Before`, `After`, `OnSuccess` and `OnFailure` hooks.

## Scheduling

`engine.Schedule(spec, *conf, data)` returns registration errors and creates a new pipeline on each trigger. Use a six-field cron expression including seconds. `CronRun` logs registration errors. Call `engine.Destroy()` to stop scheduling.

## Project layout

- `flow/` loads workflow definitions and exposes the engine API.
- `internal/core/` builds and runs pipelines.
- `internal/dag/` validates dependencies and schedules ready tasks.
- `repository/` contains built-in workflow components.
- `registry/` registers built-in and custom components.
- `sample/` contains runnable YAML examples.

The DAG implementation is adapted from [HashiCorp Terraform](https://github.com/hashicorp/terraform/tree/main/internal/dag).
