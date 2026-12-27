# StarRiver OpenTelemetry adapter

This optional Go module bridges StarRiver spans to your application's OpenTelemetry providers. It does not configure an exporter, a network connection or a global propagator.

Use a matching checkout of both modules. From the repository root, `go work init . ./contrib/otel` creates a local workspace if you do not already use one. The adapter tests can also run directly in `contrib/otel`.

```go
import (
    "context"

    "github.com/thanksloving/starriver"
    "github.com/thanksloving/starriver/contrib/otel"
    "github.com/thanksloving/starriver/flow"
)

func run(ctx context.Context, p starriver.Pipeline) (starriver.Result, error) {
    adapter, err := otel.New(nil, nil)
    if err != nil {
        return starriver.Result{}, err
    }
    dc := flow.NewDataContext(ctx, p, nil, flow.SetTracer(adapter.Start))
    result := p.Run(dc)
    return result, result.Error
}
```

`New` accepts a `trace.TracerProvider` and a `metric.MeterProvider`. Each nil argument uses the corresponding global provider. The application owns flushing and shutdown. An adapter may be shared across simultaneous runs. The StarRiver observer can remain enabled alongside it.

- Pass the extracted incoming context to the runner. Use `dc.Context()` for downstream clients. The pipeline, task and attempt form a span hierarchy. A child pipeline hangs off the calling attempt.
- `starriver.duration` is a histogram in seconds with scope, status, component (where applicable) and failure category. `starriver.retries` counts scheduled retries. The task span also records a `retry.scheduled` event with the attempt number and planned delay in seconds.
- Failures are classified as `canceled`, `timeout`, `permanent`, `transient`, `checkpoint`, `child_setup` or `component`. Span attributes include pipeline, task, request and StarRiver trace identifiers. The adapter omits raw exception text and keeps run identifiers out of metrics.
- Resuming starts new spans. The StarRiver trace identifier survives a checkpoint. Pass an appropriate incoming context to `Resume` to associate the new session with an external trace.

See [the integration test](workflow_test.go) for a complete example using in-memory providers, parallel children, a retry and a durable resume.
