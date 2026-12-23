# zamp-sdk for Go

The Go SDK for the Zamp platform: run platform actions and query datasets. It needs the standard library and, for
dataset statements, [squirrel](https://github.com/Masterminds/squirrel). It behaves like the Python SDK on the wire (the shared conformance suite in [`../conformance`](../conformance) runs against both).

It has the parts Go code needs today. The Python SDK's log blocks, questions to a person, checkpoints, mocks and
evals are not here yet; [`../PARITY.md`](../PARITY.md) maps every Python name to its Go counterpart or says that it
is Python only. When you need one of them, port it as [`../AGENTS.md`](../AGENTS.md) says.

```bash
go get github.com/Zampfi/zamp-sdk/go/v2@latest
```

Releases share the Python SDK's version number: Go tags are `go/vX.Y.Z`, so `@v2.2.0` and Python `2.2.0` are
the same release.

## Names

A name is the Python SDK's, in Go's spelling:

| Python | Go |
|---|---|
| `from zamp_sdk.db import datasets` | `import "github.com/Zampfi/zamp-sdk/go/v2/db/datasets"` |
| `ActionExecutor.execute(...)` | `actionexecutor.Execute(...)` |
| `ExecutionMode.INLINE` | `actionexecutor.ExecutionModeInline` |
| `execute(..., max_result_rows=5)` | `datasets.Execute(..., datasets.MaxResultRows(5))` |

`zamp_sdk.context` is `zampcontext`, so that it does not clash with Go's own `context`.

## Configuration

Calls go to `ZAMP_BASE_URL` with `ZAMP_AUTH_TOKEN`, which the platform sets in every run, as for the Python SDK
(`actionexecutor.BaseUrl` / `actionexecutor.AuthToken` override them per call). The run's channel, branch, eval trial and
mock case come from the other `ZAMP_*` variables.

## Call an action

```go
var out struct {
	Events []map[string]any `json:"events"`
}
err := actionexecutor.Execute(ctx, "google_calendar_list_events", map[string]any{"days": 7}, &out,
	actionexecutor.Summary("Fetching this week's events"))
```

Durable by default (POST, then poll); `actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline)`
answers in one round trip for actions the platform runs inline. A call that needs approval ends the program the way
the Python SDK does (marker line, exit 43).

## Query a dataset

```go
import sq "github.com/Masterminds/squirrel"

rows, err := datasets.Execute(ctx, sq.Select("id", "amount").From("invoices").Where(sq.Eq{"status": "open"}))

tx := datasets.Transaction()
tx.Add(sq.Update("invoices").Set("status", "paid").Where(sq.Eq{"id": 7}), datasets.ExpectedRows(1))
err = tx.Commit(ctx)
```

A statement is written with squirrel, as the Python SDK's is written with SQLAlchemy. Write it as squirrel's own
documentation does, with no placeholder setting: the SDK sends it with Postgres placeholders (`$1`, `$2`).
`datasets.Execute`, `Tx.Add` and `datasets.Stream` all take one.

For a statement squirrel has no builder for (`WITH`, `UNION`), give SQL text with `$n` arguments to the same calls:

```go
rows, err := datasets.Execute(ctx, datasets.S(
	`WITH late AS (SELECT id FROM invoices WHERE due < $1) SELECT count(*) AS n FROM late`, time.Now()))
```

Failures are `*datasets.AgentDbError`, with the SQLSTATE and statement index when the platform reported them.

A plain placeholder needs no type for a comparison with a column. Write one where the value has nothing to be
compared with (`sq.Expr("now() - ?::interval", age)`), and use `::timestamptz`, not `::timestamp`, for a time with
a zone.

## Where Go differs from Python

The wire is the same. These are the differences a caller can meet:

- An action call is not shown as a block in the live message (Python shows one when automatic action logs are on).
- `nil` params mean no params. Anything else must be a struct or a map, as Python takes a dict.
- A `float64` with no fraction is written as `5`, where Python writes `5.0`.
- An answer larger than 64 MiB is refused. Python reads any size.
- `ZAMP_BASE_URL` or `ZAMP_AUTH_TOKEN` set to nothing counts as missing. Python sends the empty value.
- `datasets.Stream` works on the statement's SQL text, so it cannot check that its key column is unique and NOT
  NULL, or that the statement has no ORDER BY, LIMIT or OFFSET of its own. Python checks these from the table's description. With
  a key that holds NULLs or repeats, rows are left out without an error.
- When the caller's `context.Context` is cancelled or runs out of time, the call returns the context's error
  (`errors.Is(err, context.Canceled)`), with the action's id when it was waiting for one. The action goes on at
  the platform.
- A connection is kept for the next call for one second; Python opens one for every request.

## Test code that uses the SDK

`ztest.New(t)` starts a stub platform: register a handler per action, run your code with `p.Context(ctx)`, and
read back every request. `ztest.CaptureExit` observes a program that halts for an approval.
