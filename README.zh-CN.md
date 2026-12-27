# StarRiver

[English](README.md) | [日本語](README.ja.md) | [简体中文](README.zh-CN.md)

StarRiver（星河）是一个基于有向无环图（DAG）的 Go 流程编排 SDK。通过 YAML、JSON 或 Go 配置组合内置组件和自定义组件，按依赖关系并发执行。

## 离线查看执行图

[城市摘要示例](sample/parallel.yml) 先按条件分支，用两个并发任务生成四张城市卡片，再汇总结果。用浏览器打开 `run.html`，可以查看依赖、状态、耗时和尝试记录。选择 `render_cards` 即可进入每一次迭代的子流程。

```sh
go run ./sample -config sample/parallel.yml -plan -html plan.html
go run ./sample -config sample/parallel.yml -history .runs -run-id digest-1 -html run.html
go run ./sample -history .runs -list
go run ./sample -history .runs -run-id digest-1 -view -html replay.html
```

![城市摘要执行图，包含四次循环和一条已跳过的分支](docs/explorer.png)

`-plan` 只预览流程定义，不调用组件。`-view` 直接从历史记录生成报告，无需读取 YAML 或再次执行。每次新运行都要使用新的 ID。报告包含任务名、依赖、状态和耗时，会排除输入输出、条件值、请求 ID 和错误原文。

## 基本概念
* 流程（Pipeline）：即整个流程，由一个又一个的任务根据依赖关系组合而成。
* 任务（Task）：每个流程中的一个节点，执行某个业务逻辑。可能有直接输出也可能没有输出。结果可以放置到工作台上，供其他任意任务使用。
* 节点（Node）：流程中的节点，系统当前提供了两种特殊的内置节点。`@any`（任意依赖满足）节点和 `@not`（单个依赖失败）节点。
* 组件（Component）：用户自定义的任务节点，通过实现一系列特殊的接口即可自由添加到流程中。
* 边（Edge）：流程中的依赖关系。每条边都有方向，Source → Target，表示 Target依赖 Source 成功执行才可执行。同时每条边还可以携带属性。
* 工作台（DataContext）：流程中的节点想要获取数据时，从工作台获取；若有输出供其他节点使用，也需要将其设置到工作台中。

## 设计思想

![1.png](docs/1.png)

## 逻辑关系
### ANY 或关系
当某个（或多个）task 有多个前置的依赖 task，且它并不要求所有的前置依赖都成功，只要有一个成功即可执行。那可以使用系统提供的 Any 节点，这个节点不做任何的业务逻辑，只在依赖的节点有任一成功时，将自身也标记为成功，以便流程继续执行。

![2.png](docs/2.png)

### AND 与关系
多个依赖必须全部满足时，系统默认支持，未引入任何内置节点。

![3.png](docs/3.png)

### Not 非关系
当唯一的依赖节点执行失败时，进入降级分支。

![4.png](docs/4.png)

对应的逻辑如下。
```
if A then
   D
else if C then
   D
```
## 执行数据获取
每个节点获取数据的地方有三个。
* 边属性
* 依赖节点输出
* 工作台共享数据

![5.png](docs/5.png)

每个节点可以通过 DataContext 获取指定的数据，整个数据获取流程如下：
1. 数据会优先从依赖的边的属性获取，若未获取，则进入2
2. 从上个节点的输出结果中获取，若未获取，则进入3
3. 从工作台共享数据中获取。

如果多个上游提供同名属性或输出，同一优先级按上游任务 ID 字典序取第一个。流程结果先查叶子节点的输出，再查共享数据。并发任务写入同一共享键时应自行建立依赖来指定先后顺序。

## 条件选择与调度

每个流程保留一个根节点。多个独立任务可以共同依赖一个无前置依赖的 `"@any"` 根节点。任务 ID 必须唯一，禁止自引用、环和重复依赖。内置节点名以 `@` 开头，在 YAML 中需要加引号。

```yaml
depends:
  - task: profile
    condition:
      key: user_level
      operator: in
      value: [C4, C5]
    properties:
      channel: app
```

条件只读取本条边的属性、对应上游输出和共享数据。支持 `in`、`==`、`!=`、`>`、`<`、`>=` 和 `<=`。旧配置的 `type` 仍可作为 `operator` 的别名。`in` 要求列表。JSON 数字按十进制精确比较，支持小数、指数和大整数。等值判断区分数字和字符串。缺少键时条件不匹配，读取超时或数字非法时目标任务失败。

| 场景 | 处理方式 |
| --- | --- |
| 普通依赖 | 所有依赖通过且条件满足才执行。未命中分支及其普通后继标为 `skipped` |
| `@any` | 等各上游返回后，只要一条依赖通过即可放行。全部失败时保留错误 |
| `@not` | 只接受一个依赖，实际失败才触发降级。条件未命中和阻塞都不会触发降级 |
| `skip_execution: true` | 依赖满足时跳过组件执行，向下游放行 |
| `always_pass: true` | 保留任务真实状态，业务失败仍放行，阻塞仍需恢复 |
| `abort_if_error: true` | 遇到未被 `always_pass` 放行的错误时取消本次流程 |
| `blocked` | 仍需等待的后继保持 `init`。保存快照后才能恢复 |

`concurrency` 默认值为 10。实际运行的任务同时受本流程和各级父流程的上限约束，组件超时后会占用额度直到退出。组件应监听 `dc.Done()`，并把任务上下文传给外部调用。可设置流程超时来限制等待空闲额度的时间。任务超时从派发时开始，优先使用任务配置，其次使用注册时的默认值。YAML 支持 `timeout: 2s`，JSON 还支持整数纳秒。

## 快速运行

使用 Go 1.21.5 或更新版本，在仓库根目录运行。

```sh
go build ./...
go test ./...
go run ./sample -config sample/loop.yml
```

[离线示例](sample/loop.yml) 用 `RegExp` 提取三个字符，再由 `Loop` 取前两项。每轮通过 `SubPipeline` 调用模板，得到 `0=a` 和 `1=b`。不带参数的 `go run ./sample` 使用 [demo.yml](sample/demo.yml)，其中的 ChatGPT 步骤需要外部服务和有效令牌。请保留仓库中的占位符。

```go
// 需要导入 context、os 和 github.com/thanksloving/starriver/flow。
raw, err := os.ReadFile("sample/loop.yml")
if err != nil { panic(err) }
conf, err := flow.LoadPipelineByYamlStrict(string(raw)) // JSON 使用 flow.LoadPipelineByJsonStrict
if err != nil { panic(err) }
p, err := flow.NewPipeline(*conf)
if err != nil { panic(err) }
dc := flow.NewDataContext(context.Background(), p, nil)
engine := flow.NewRiverEngine()
defer engine.Destroy()
result := engine.Run(dc, p)
if result.Error != nil { panic(result.Error) }
```

推荐使用严格加载器检查未知配置字段，检查范围包括 `Loop` 和 `SubPipeline` 中以字面量给出的子流程。`env`、`properties` 和普通字面量中的业务键可以自定义。严格加载器还会拒绝重复的 JSON 键和包含多份文档的 YAML。

原有的 `LoadPipelineByYaml` 和 `LoadPipelineByJson` 仍允许额外的流程元数据。所有加载器都会拒绝依赖项、条件和重试策略中的未知字段，避免因拼写错误跳过条件判断或扩大重试范围。

每次独立执行都用同一份配置新建 Pipeline 和 DataContext。引擎可复用。`engine.Schedule(spec, *conf, data)` 使用含秒的六字段 cron 表达式，注册失败时返回错误，每次触发都会新建流程。`CronRun` 会把注册错误写入日志。使用 `engine.Destroy()` 停止调度。

## 任务重试

任务默认只执行一次。对可安全重复执行的任务，在 `config.retry` 中开启重试。下面的配置最多执行四次，三次等待分别为 200、400 和 500 毫秒。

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

- `max_retries` 只计算首次执行之后的重试，设为 0 可关闭。等待时间从 `initial_delay` 开始逐次翻倍，默认立即重试。`max_delay` 限制单次等待时间，0 表示不设上限。退避期间不占用执行额度。
- `timeout` 限制本次运行中任务的全部尝试与等待时间。`attempt_timeout` 限制单次尝试，包含等待执行额度的时间。上一轮执行退出后才会再次调用组件。若组件用 `dc.WithTimeout` 自行缩短期限，需设置外层超时，才能限制等待退出的时间并允许重试。
- 开启重试后，普通组件错误默认可重试。设为 `only_transient: true` 时，只重试超时及通过 `starriver.Transient(err)` 或 `Retryable() bool` 返回 true 标记的错误。可用 `starriver.Permanent(err)` 禁止重试。取消、致命错误、参数绑定失败、panic 和检查点错误都不会触发重试。
- `Loop` 和 `SubPipeline` 将策略传给内部任务。子任务可显式配置自己的策略来替换继承值。阻塞恢复会沿用原尝试编号和剩余次数。修改策略后不能再用原检查点恢复。

组件内可用 `starriver.Attempt(dc)` 读取当前尝试编号，从 1 开始。每次尝试都会执行相应的组件钩子。分支判断、`always_pass` 和 `abort_if_error` 只看最终结果。引擎不会回滚共享数据写入或外部副作用，扣款等操作应使用稳定的幂等键。

## 循环与子流程

需要重复处理一组输入时使用 `Loop`，需要复用一段有独立工作台的子图时使用 `SubPipeline`。两者可以嵌套，子图内部仍按 DAG 校验和调度。下面的循环会依次产生 `hello A` 和 `hello B`。

```yaml
name: greetings
result: [Results]
pipeline:
  - task: greet
    name: Loop
    config:
      params:
        - {name: Items, type: literal, literal: [A, B]}
        - name: PipelineConf
          type: literal
          literal:
            result: [line]
            pipeline:
              - task: render
                name: Template
                config:
                  params:
                    - {name: Template, type: literal, literal: 'hello {{ str "loop_item" }}'}
                    - {name: OutputKey, type: literal, literal: line}
```

- 两者都接受 `PipelineConf` 和可选的 `InputData`。即使输入列表为空，静态子图也会在构建时校验。每次迭代复用执行计划，单独创建执行器和工作台。子流程最多嵌套 32 层。`SubPipeline` 将子流程声明的输出放入 `Result`。
- `Loop` 接受数组或切片 `Items`，默认串行运行，按输入顺序输出 `Results`。键名默认为 `loop_item` 和从零开始的 `loop_index`，可用 `ItemKey`、`IndexKey` 修改。`MaxLoop` 为 0 时遍历全部，正数限制次数。
- 在 `Loop` 的 `config.params` 中加入 `{name: Parallelism, type: literal, literal: 4}`，最多可同时处理四项。该值须为正整数，父流程的并发上限仍然生效。遇到需要中断的错误会取消同批迭代。并行执行中，部分项阻塞时其他项仍可完成，恢复后只重新执行阻塞项。请保持输入顺序，并用支持并行检查点的执行器恢复。
- `BreakOnError` 默认开启。关闭后，业务失败项在结果中占一个 `nil` 位置。即便配置了 `always_pass: true`，子流程构建、检查点保存或恢复失败也会终止流程。可用 `errors.Is` 配合 `flow.ErrChildSetup` 或 `flow.ErrCheckpoint` 区分这两类错误。子流程阻塞时，父流程保存当前子流程和已完成的结果。保持流程定义和输入列表顺序不变，恢复后从当前项继续。
- 子流程继承父级取消信号、日志和内置存储的编解码器。在工作台上使用 `flow.SetChildEventHandler(handler)` 可接收子流程事件。

## 阻塞与恢复

组件可返回 `helper.NewBlockedResponse()`，也可通过 `helper.NewBlockedDataResponse(data)` 保存节点数据。请成对保存 `result.State` 和 `result.Snapshot`。`Rebuild` 会核对任务状态与流程定义，保留已完成任务和等待汇合的任务已经做出的条件判断，允许通过 `initialData` 覆盖共享数据。旧快照若无法区分跳过原因或还原失败处理结果，会返回可用 `errors.Is(err, flow.ErrCheckpoint)` 判断的错误。

```go
if result.Status == starriver.PipelineStatusBlocked {
    store := flow.NewSharedDataStore()
    if err := store.Unmarshal(result.Snapshot); err != nil { panic(err) }
    dc, resumed, err := flow.Rebuild(context.Background(), *conf, result.State, store, nil)
    if err != nil { panic(err) }
    result = engine.Run(dc, resumed)
    if result.Error != nil { panic(result.Error) }
}
```

新版写入 v2 检查点，默认 JSON 编解码器直接嵌入子流程快照。新版仍可读取 v1，负责恢复 v2 快照的工作进程需要先升级。刚创建的空存储无法恢复流程。自定义存储若需读取没有版本元数据的旧快照，应实现 `HasLegacySnapshot() bool`，仅在已加载旧快照时返回 true。

JSON 配置和默认快照中的动态数字会解码为 `json.Number`。可使用 `flow.NewSharedDataStore(flow.WithCodec(codec))` 创建存储，通过 `flow.SetSharedDataStore(store)` 注入。自定义存储可实现 `NewChildStore() starriver.SharedDataStore` 为子流程创建独立存储。

## 执行历史与进程恢复

引入 `github.com/thanksloving/starriver` 下的 `history` 和 `visualize` 包。下面的 `ctx` 是调用方上下文，`inputs` 是 `map[string]any`，`w` 是写入报告的 `io.Writer`。

```go
store, err := history.Open(".runs")
if err != nil { panic(err) }
result := store.Run(ctx, "order-42", *conf, inputs)
if result.Error != nil { panic(result.Error) }
record, err := store.Get("order-42")
if err != nil { panic(err) }
if err := visualize.WriteHTML(w, *conf, record.Events); err != nil { panic(err) }
```

- `store.List()` 按最近更新时间倒序返回摘要。`Get` 可查看历次运行和恢复、事件、任务状态及最终输出。`Run` 使用运行 ID 设置请求标识，采用内置 JSON 存储。
- 对于阻塞或中断的执行，重新打开目录，使用相同定义调用 `store.Resume(ctx, "order-42", *conf, overrides)`。命令行使用 `-config`、`-history`、`-run-id` 和 `-resume`。进程意外退出时记录保留 `running` 状态，恢复时上一段执行会标为 `interrupted`。文件锁可阻止同一个 ID 被同时执行。
- 引擎按任务保存进度，包括子流程中的任务。重启后会保留重试次数及退避截止时间。中断时正在执行的尝试可能重放，外部操作应保持幂等。数据需可序列化为 JSON。检查点包含输入、输出或错误详情，请使用支持文件锁和原子重命名的私有本地目录。同步保存检查点会增加磁盘开销。

## 执行追踪

运行离线示例可将事件按行写成 JSON。也可以在上面的运行示例中为引擎配置回调。以下 Go 代码使用 `fmt`、`github.com/thanksloving/starriver` 和它的 `flow` 包。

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

- `SetEngineObserver` 同时适用于 `Run` 和 `Schedule`。给 `NewDataContext` 或 `Rebuild` 传入 `flow.SetObserver(fn)` 可以单独指定本次运行的回调，直接调用 `p.Run(dc)` 时也生效。传入 `flow.SetObserver(nil)` 可关闭本次观察。
- 流程、任务和每次尝试都有开始与结束事件。任务耗时包含条件检查、重试及退避等待。单次尝试的耗时包含等待执行额度的时间。调度器直接跳过的任务尝试次数为 0。`retry.scheduled` 记录失败的尝试编号和计划等待时间，等待期间取消后不会再执行下一次尝试。JSON 中的耗时和等待时间以纳秒为单位。
- 用 `SpanID` 配对开始与结束事件，用 `ParentSpanID` 关联循环和子流程。组件内可用 `flow.TraceFromContext(dc.Context())` 获取当前链路信息及其是否存在。根流程的 `TraceID` 默认使用原始请求 ID，开启观察时会保存到检查点。恢复时会分配新的 `SpanID`，已完成的任务不会重复上报。

同一次运行内的回调串行执行，根流程会等事件交付完成再返回。请尽快完成回调。跨运行共享状态时需自行同步。事件不含任务输入和输出，导出前请对错误消息中的敏感信息脱敏。

## OpenTelemetry

请使用同一版本的引擎和适配器。在仓库根目录执行 `go work init . ./contrib/otel`，已有工作区则把两个模块加入其中。适配器需要单独执行 `go -C contrib/otel test ./...`。

通过独立可选模块 [`github.com/thanksloving/starriver/contrib/otel`](contrib/otel) 接入。传入应用现有的追踪和指标提供器，传 `nil` 时使用相应的全局提供器。核心引擎不依赖 OpenTelemetry。

```go
adapter, err := otel.New(tracerProvider, meterProvider)
if err != nil { panic(err) }
dc := flow.NewDataContext(ctx, pipeline, nil, flow.SetTracer(adapter.Start))
result := pipeline.Run(dc)
```

组件调用下游服务时使用 `dc.Context()`。流程、任务和每次尝试的 span 会继承传入的追踪上下文。`starriver.duration` 按秒记录耗时，`starriver.retries` 统计已安排的重试。适配器仅导出错误分类，省略错误原文。`store.Run` 和 `store.Resume` 也接受同一个 `flow.SetTracer` 选项。

## 自定义组件

引擎在构建时复制配置，每次调用组件都会单独复制字面量中的 map 和切片。从共享存储读取的值、运行时句柄和带私有字段的 Go 对象仍可能共享，修改这些值时需要同步访问。

组件实现 `starriver.Executable` 的 `ID()` 和 `Execute`。需要参数时实现 `ParameterNew() interface{}`，每次返回新的结构体指针。可嵌入 `helper.SkeletonWithParameter` 提供这两个辅助方法。

```go
package example

import (
    "github.com/thanksloving/starriver"
    "github.com/thanksloving/starriver/helper"
    "github.com/thanksloving/starriver/registry"
)

type greeting struct{ helper.SkeletonWithParameter }
type input struct {
    Name string
    Prefix string `default:"Hello"`
}

func (g *greeting) Execute(dc starriver.DataContext, param any) starriver.Response {
    p := param.(*input)
    return helper.NewSuccessDataResponse(map[string]any{"line": p.Prefix + " " + p.Name})
}

func init() {
    registry.Register("Greeting", "生成问候语", func(id string) starriver.Executable {
        return &greeting{helper.NewSkeletonWithParameter(id, input{})}
    }, registry.Input([]starriver.InputParam{{Key: "Name", Required: true}, {Key: "Prefix"}}),
        registry.Output(map[string]starriver.OutputValue{"line": {Desc: "问候语"}}))
}
```

流程构建时会固定本次执行使用的组件注册信息。`config.params` 中的 `name` 对应导出的 Go 字段名。`literal` 提供固定值，`variable` 从工作台取值，`complex` 递归构造数组，`mapping` 递归构造映射。构建时会检查注册声明的必填项、重名参数和字面量类型。执行时找不到必填变量会返回错误，可选变量保留默认值。组件可通过 `dc.Set(key, value)` 共享数据，或通过返回值只向直接后继输出。

注册时可指定 `registry.Namespace("demo")`，任务需配置对应的 `namespace`。内置组件可参考 [template.go](repository/template.go) 和 [init.go](repository/init.go)。可选回调包括 `Before(dc)`、`After(dc, resp)`、`OnSuccess(dc, data)`、`OnFailure(dc, err)`，签名见 [types.go](types.go)。

DAG 代码基于 [HashiCorp Terraform DAG](https://github.com/hashicorp/terraform/tree/main/internal/dag) 修改。
