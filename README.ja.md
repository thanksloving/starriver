# StarRiver

[English](README.md) | [日本語](README.ja.md) | [简体中文](README.zh-CN.md)

StarRiver は、有向非巡回グラフ（DAG）としてワークフローを構築・実行する Go SDK です。YAML、JSON、または Go の設定からワークフローを定義し、組み込みタスクや独自タスクを組み合わせて、依存関係のないタスクを並行実行できます。

## 主な機能

- DAG の検証と依存関係に基づくタスク実行
- 条件付きエッジ、`@any` による合流、`@not` によるフォールバック
- パイプラインごとの並行数、タスクタイムアウト、キャンセル、スナップショット
- 型付きパラメーターと出力を持つ独自コンポーネント
- `Loop` による逐次・並列処理と `SubPipeline` による子ワークフロー
- ローカルの実行履歴、チェックポイント、プロセス再起動後の復旧
- タスクの再試行、任意で導入できる OpenTelemetry 連携、オフラインの DAG レポート

循環参照を含むグラフは拒否されます。有限回の反復には `Loop` を、再利用可能な子グラフには `SubPipeline` を使用してください。

## 必要環境

Go 1.21.5 以降が必要です。次のコマンドはリポジトリのルートで実行します。

```sh
go build ./...
go test ./...
go run ./sample -config sample/loop.yml
```

ループのサンプルは外部サービスを使いません。既定の `sample/demo.yml` は ChatGPT 互換 API を呼び出すため、有効なトークンが必要です。

## オフラインで実行結果を見る

[Daily digest](sample/parallel.yml) は条件分岐後、2 ワーカーで 4 枚のカードを作り、結果を集約します。ブラウザで `run.html` を開くと、依存関係、所要時間、試行履歴を確認できます。`render_cards` を選ぶと、反復ごとの子フローに移動できます。

```sh
go run ./sample -config sample/parallel.yml -plan -html plan.html
go run ./sample -config sample/parallel.yml -history .runs -run-id digest-1 -html run.html
go run ./sample -history .runs -list
go run ./sample -history .runs -run-id digest-1 -view -html replay.html
```

![Daily digest の実行グラフ。4 回の反復とスキップされた分岐を表示](docs/explorer.png)

`-plan` はコンポーネントを実行せず、定義をプレビューします。`-view` は履歴だけからレポートを生成します。新しく実行するときは未使用の ID を指定します。レポートにはタスク名、依存関係、状態、所要時間が表示されます。入出力、条件値、リクエスト ID、エラー本文は含まれません。

## ワークフローの実行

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

JSON の場合は `flow.LoadPipelineByJsonStrict` を使います。どちらの厳格なローダーも、`Loop` と `SubPipeline` のリテラルで指定した子定義を含め、未知の設定項目を拒否します。`env`、`properties`、通常のリテラルには任意のキーを使えます。JSON の重複キーと複数の YAML ドキュメントもエラーになります。

従来の `LoadPipelineByYaml` と `LoadPipelineByJson` は追加のメタデータを受け付けます。どのローダーも、依存関係、条件、再試行設定の未知の項目を拒否します。これにより、入力ミスで条件が無効になったり、再試行の対象が広がったりするのを防ぎます。

独立した実行ごとに新しい Pipeline と DataContext を作成してください。RiverEngine は再利用できます。完了した Pipeline インスタンスは再実行できません。

## ワークフローの構成

以下の `LoadProfile` と `CheckPremium` は説明用の独自コンポーネントです。使用前に登録してください。

パイプラインにはルートノードが一つ必要で、タスク ID は一意でなければなりません。独立した分岐を作る場合は、依存関係を持たない `"@any"` を共通ルートとして使用できます。各タスクは依存先の完了後に実行されます。通常のタスクは、すべての依存先と条件が成功した場合に実行されます。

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

条件演算子は `in`、`==`、`!=`、`>`、`<`、`>=`、`<=` です。従来の `type` キーも `operator` の別名として使用できます。`in` の値にはリストを指定します。JSON の数値は小数、指数表記、大きな整数の精度を保って比較します。等値判定では文字列と数値を区別します。キーが存在しない場合は条件不一致となり、読み取りのタイムアウトや不正な数値は対象タスクの失敗になります。

タスクがデータを取得する順序は次のとおりです。

1. 入力エッジのプロパティ
2. 依存先タスクの出力
3. 共有 DataContext

複数の依存先が同じキーを出力する場合、タスク ID の辞書順で最初の値が使用されます。同じ共有キーへの同時書き込みを避けるか、依存関係で実行順を指定してください。パイプラインの結果は、まず末端タスクの出力を検索し、次に共有データを検索します。

## 分岐とタスク設定

| 設定 | 動作 |
| --- | --- |
| `@any` | 依存先のうち一つ以上が成功すれば通過します。すべて失敗した場合は、その失敗が結果に残ります。 |
| `@not` | 依存先は一つだけ指定できます。そのタスクが実際に失敗した場合に通過します。スキップ、条件不一致、ブロックでは発動しません。 |
| `skip_execution` | 依存条件を満たしたうえで、コンポーネントを実行せず後続へ進みます。 |
| `always_pass` | 業務処理が失敗しても後続へ進みます。タスク状態には失敗が記録されます。ブロック状態は復元が必要です。 |
| `abort_if_error` | エラーレベルの失敗時にパイプラインをキャンセルします。 |
| `timeout` | パイプラインまたはタスクの期限を設定します。タスクの値はコンポーネント既定値より優先され、親コンテキストの期限も適用されます。 |

`concurrency` の既定値は 10 です。実行中のタスクには自身とすべての親パイプラインの上限が適用されます。タイムアウト後もコンポーネントが終了するまで実行枠を保持します。`dc.Done()` を監視し、外部呼び出しにもコンテキストを渡してください。枠の空きを待つ時間も制限するには、パイプラインに期限を設定します。

## タスクの再試行

既定ではタスクを 1 回だけ実行します。安全に繰り返せるタスクの `config.retry` に再試行の条件を指定できます。次の例では、200 ms、400 ms、500 ms の間隔を空けて合計で最大 4 回実行します。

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

- `max_retries` は初回を除く再試行回数です。0 で無効になります。待機時間は `initial_delay`（既定値は 0）から倍増し、`max_delay`（0 は上限なし）で頭打ちになります。待機中は実行枠を解放します。
- `timeout` は今回の実行中の全試行と待機時間に適用されます。`attempt_timeout` は実行枠の待機を含む 1 回の試行の上限です。前の処理が終了してから次の試行を開始します。コンポーネントが `dc.WithTimeout` で期限を短くする場合は、終了待ちの時間を制限して再試行できるように、外側にもタイムアウトを設定してください。
- 再試行を有効にすると、通常のコンポーネントエラーが対象になります。`only_transient: true` ではタイムアウトと、`starriver.Transient(err)` または `Retryable() bool` が true を返すことで一時的と明示したエラーだけを再試行します。`starriver.Permanent(err)` で再試行を禁止できます。キャンセル、致命的な障害、パラメーターの割り当て失敗、panic、チェックポイントのエラーは対象外です。
- `Loop` と `SubPipeline` はポリシーを子タスクに引き継ぎます。子タスクで明示したポリシーが優先されます。ブロックから再開するときは試行番号と残り回数を維持します。ポリシーを変更した場合、元のチェックポイントは使用できません。

コンポーネント内で `starriver.Attempt(dc)` を呼ぶと、1 から始まる試行番号を取得できます。フックは試行ごとに実行されます。分岐、`always_pass`、`abort_if_error` は最終結果に従います。共有データの更新や外部への副作用は取り消されません。決済などには試行間で同じ冪等性キーを使用してください。

## ループと子ワークフロー

`Loop` は既定では各項目の子パイプラインを順番に実行します。スライスまたは配列を `Items` に渡すと、順序を維持した `Results` を返します。現在の値は `loop_item`、0 始まりの位置は `loop_index` です。名前は `ItemKey` と `IndexKey` で変更できます。`MaxLoop` は実行回数を制限し、0 の場合は追加制限なしです。`BreakOnError` は既定で有効です。無効にすると失敗した項目は `nil` として結果に残ります。

`Loop` の `config.params` に `{name: Parallelism, type: literal, literal: 4}` を加えると、最大 4 項目を並列に処理します。正の整数を指定してください。親の並行数の上限も適用され、結果は入力順です。処理を中断するエラーが起きると、他の反復もキャンセルされます。並列実行中に一部がブロックされても他の項目は完了できます。再開時にはブロックされた項目だけを再実行します。入力順を維持し、並列チェックポイントに対応したワーカーで復元してください。

`SubPipeline` は子パイプラインの結果を `Result` に格納します。どちらも `PipelineConf` と任意の `InputData` を受け取ります。静的な子定義はループが空でも構築時に検証されます。各反復では実行計画を再利用し、実行インスタンスとストアを新しく作成します。ネストの上限は 32 階層です。

`sample/loop.yml` は `a`、`b`、`c` を抽出し、最初の二項目について子ワークフローを実行します。

```sh
go run ./sample -config sample/loop.yml
```

子タスクがブロックされると親がチェックポイントを保存します。定義と項目の順序を変えずに復元すると、その項目から再開できます。子フローの構築やチェックポイントの処理に失敗すると、`BreakOnError: false` や `always_pass: true` でも実行が止まります。`errors.Is` と `flow.ErrChildSetup` または `flow.ErrCheckpoint` で判別できます。子は親のキャンセル、ロガー、組み込みストアのコーデックを引き継ぎます。子のイベントを受け取るにはデータコンテキストに `flow.SetChildEventHandler(handler)` を指定します。

## ブロックと再開

外部対応が必要な場合、コンポーネントは `helper.NewBlockedResponse()` または `helper.NewBlockedDataResponse(data)` を返せます。返されたタスク状態とデータスナップショットを保存し、外部条件が整った後でパイプラインを再構築します。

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

タスク状態とスナップショットを対で保存してください。`Rebuild` はタスク状態と定義を照合し、完了済みタスクと合流待ちのタスクで確定した分岐判定を維持します。共有データは初期データで上書きできます。旧形式でスキップや失敗の判定を復元できない場合は `errors.Is(err, flow.ErrCheckpoint)` でエラーを判別できます。

新しいチェックポイントはバージョン 2 です。既定の JSON コーデックは子のスナップショットを直接埋め込みます。バージョン 1 の読み込みにも対応しています。バージョン 2 を復元するワーカーは事前に更新してください。作成直後の空のストアからは復元できません。バージョン情報のない旧形式を扱う独自ストアは `HasLegacySnapshot() bool` を実装し、旧形式を読み込んだ場合だけ true を返してください。

JSON 設定と既定のスナップショットで動的な数値は `json.Number` として読み込まれます。別のコーデックを使う場合は `flow.NewSharedDataStore(flow.WithCodec(codec))` で作成したストアを `flow.SetSharedDataStore(store)` で指定します。独自ストアでは `NewChildStore() starriver.SharedDataStore` を実装して子専用のストアを作成できます。

## 実行履歴と再起動後の復旧

`github.com/thanksloving/starriver` 配下の `history` と `visualize` パッケージを使います。`ctx` は呼び出し元のコンテキスト、`inputs` は `map[string]any`、`w` はレポートの出力先となる `io.Writer` です。

```go
store, err := history.Open(".runs")
if err != nil { panic(err) }
result := store.Run(ctx, "order-42", *conf, inputs)
if result.Error != nil { panic(result.Error) }
record, err := store.Get("order-42")
if err != nil { panic(err) }
if err := visualize.WriteHTML(w, *conf, record.Events); err != nil { panic(err) }
```

- `store.List()` は更新日時の降順で一覧を返します。`Get` で各セッション、イベント、タスクの状態、最終出力を確認できます。`Run` がリクエスト ID を設定し、組み込みの JSON ストアを使います。
- ブロック中または中断した実行は、同じディレクトリを開き、同じ定義で `store.Resume(ctx, "order-42", *conf, overrides)` を呼び出して再開します。CLI では `-config`、`-history`、`-run-id`、`-resume` を指定します。プロセスが途中で終了すると状態は `running` のまま残り、再開時に前のセッションが `interrupted` になります。ファイルロックにより同時書き込みを防ぎます。
- 子タスクを含め、タスク単位で進捗を保存します。再試行の回数と待機期限は再起動後も維持されます。中断時に処理中だった試行は再実行される場合があります。外部操作は冪等にし、データは JSON に変換できる形式にしてください。入出力やエラーの詳細が保存されるため、ファイルロックとアトミックなリネームをサポートする非公開のローカルディレクトリを使います。保存時には同期 I/O が発生します。

## 実行トレース

オフラインのサンプルでは、イベントを 1 行ずつ JSON で出力できます。上の実行例でエンジンにコールバックを設定する場合は、`fmt`、`github.com/thanksloving/starriver`、その `flow` パッケージをインポートします。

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

- `SetEngineObserver` は `Run` と `Schedule` に適用されます。`NewDataContext` または `Rebuild` に `flow.SetObserver(fn)` を渡すと、その実行だけ設定を上書きできます。`pipeline.Run(dc)` を直接呼ぶ場合にも使えます。`flow.SetObserver(nil)` で無効にできます。
- パイプライン、タスク、各試行の開始と終了を記録します。タスクの所要時間には条件判定、再試行、待機時間が含まれます。各試行の所要時間には実行枠の待機も含まれます。スケジューラが実行を省略したタスクの試行回数は 0 です。`retry.scheduled` は失敗した試行番号と次の試行までの予定待機時間を示します。キャンセルされた場合は次の試行を開始しません。JSON 内の所要時間と待機時間の単位はナノ秒です。
- `SpanID` で開始と終了を対応付け、`ParentSpanID` でループや子パイプラインをたどれます。コンポーネント内では `flow.TraceFromContext(dc.Context())` がトレース情報とその有無を返します。ルートの `TraceID` は既定で元のリクエスト ID と同じになり、記録中はチェックポイントに保存されます。再開時は新しいスパンを作成し、完了済みのタスクは記録しません。

同じ実行内ではコールバックを一つずつ呼び出し、すべてのイベントを届けてからルートの実行が終了します。処理は短く保ち、複数の実行で状態を共有するときは同期してください。イベントにタスクの入出力は含まれません。外部に送る前に、エラーメッセージ内の機密情報をマスクしてください。

## OpenTelemetry

エンジンとアダプターは同じリビジョンを使います。リポジトリのルートで `go work init . ./contrib/otel` を実行するか、既存のワークスペースに両モジュールを追加してください。アダプターのテストは `go -C contrib/otel test ./...` で別途実行します。

任意の追加モジュール [`github.com/thanksloving/starriver/contrib/otel`](contrib/otel) をインポートします。アプリケーションのトレーサーとメーターのプロバイダーを渡します。`nil` なら対応するグローバルプロバイダーを使用します。コアは OpenTelemetry に依存しません。

```go
adapter, err := otel.New(tracerProvider, meterProvider)
if err != nil { panic(err) }
dc := flow.NewDataContext(ctx, pipeline, nil, flow.SetTracer(adapter.Start))
result := pipeline.Run(dc)
```

下流へのリクエストには `dc.Context()` を使います。パイプライン、タスク、試行のスパンは呼び出し元のコンテキストを継承します。`starriver.duration` は秒単位の所要時間、`starriver.retries` は再試行の予約回数です。エラー本文を記録せずに原因を分類します。`store.Run` と `store.Resume` にも同じ `flow.SetTracer` を渡せます。

## コンポーネントの作成

ビルド時に設定をコピーし、リテラルのマップとスライスは呼び出しごとに複製します。共有ストアから取得した値、実行時のハンドル、非公開フィールドを持つ Go オブジェクトは共有される場合があります。変更時にはアクセスを同期してください。

コンポーネントは `starriver.Executable` を実装します。設定パラメーターが必要な場合は `WithParameters` も実装してください。`ParameterNew` は呼び出しごとに新しい構造体ポインターを返す必要があります。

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
    registry.Register("Greeting", "あいさつを作成", func(id string) starriver.Executable {
        return &greeting{helper.NewSkeletonWithParameter(id, greetingParams{})}
    }, registry.Input([]starriver.InputParam{{Key: "Name", Required: true}}),
        registry.Output(map[string]starriver.OutputValue{
            "line": {Desc: "あいさつ文"},
        }))
}
```

構築前にコンポーネントを登録します。登録内容はその実行中、子を含めて固定されます。`registry.Namespace("example")` で設定した名前空間はタスクの `namespace` に指定できます。

パラメーター型は `literal`、`variable`、`complex`（配列）、`mapping`（マップ）です。必須入力、名前の重複、リテラルの型は構築時に検証します。必須変数が見つからない場合は実行時にエラーになります。任意のフック `Before`、`After`、`OnSuccess`、`OnFailure` の定義は [types.go](types.go) にあります。

## スケジューリング

`engine.Schedule(spec, *conf, data)` は登録エラーを返し、起動のたびに新しいパイプラインを作成します。秒を含む 6 フィールドの cron 式を指定します。`CronRun` は登録エラーをログに記録します。停止するには `engine.Destroy()` を呼び出します。

## ディレクトリ構成

- `flow/` はワークフロー設定の読み込みとエンジン API を提供します。
- `internal/core/` はパイプラインを構築・実行します。
- `internal/dag/` は依存関係を検証し、実行可能なタスクをスケジュールします。
- `repository/` は組み込みコンポーネントを格納します。
- `registry/` は組み込みおよび独自コンポーネントを登録します。
- `sample/` は実行可能な YAML サンプルを格納します。

DAG 実装は [HashiCorp Terraform](https://github.com/hashicorp/terraform/tree/main/internal/dag) を基にしています。
