# zamp-sdk for Go

The Go SDK for the Zamp platform: run platform actions, query datasets, show progress in the agent's live message, ask
a person, and pick up a program where it stopped. It needs the standard library and, for dataset statements,
[squirrel](https://github.com/Masterminds/squirrel). It behaves like the Python SDK on the wire (the shared conformance
suite in [`../conformance`](../conformance) runs against both).

The Python SDK's mocks and evals are not here yet; [`../PARITY.md`](../PARITY.md) maps every Python name to its Go
counterpart or says that it is Python only. When you need one of them, port it as [`../AGENTS.md`](../AGENTS.md) says.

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
| `from zamp_sdk import user_input` | `import "github.com/Zampfi/zamp-sdk/go/v2/userinput"` |
| `Checkpoint(key="k")` | `checkpoint.NewCheckpoint(ctx, checkpoint.Key("k"))` |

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

When the run has automatic action logs on, each call shows as a block in the live message, with the summary as its
title. `actionexecutor.LogAction(true)` or `(false)` decides for one call.

## When a call fails

`errors.Is` says at which stage it failed. A failed call matches exactly one of these:

| Error in `actionexecutor` | What happened |
|---|---|
| `ErrValidation` | Invalid input, such as params that are not an object. Nothing was sent. |
| `ErrMissingConfig` | No base URL or no token. Nothing was sent. |
| `ErrRequestFailed` | The HTTP request failed: a status that is not 2xx, a network error, or no answer in time. |
| `ErrInvalidResponse` | The SDK cannot use the answer: not JSON, too large, or without an id or a status it knows. |
| `ErrActionFailed` | The action ran and ended in failure. |
| `ErrActionTimeout` | The SDK stopped waiting for a durable action. It is still running at the platform. |

`errors.As` gives the details:

```go
err := actionexecutor.Execute(ctx, "create_invoice", params, &out)
var failure *actionexecutor.HttpClientError
switch {
case errors.Is(err, actionexecutor.ErrActionFailed):
	return fmt.Errorf("the invoice was not created: %w", err) // the platform's own words
case errors.As(err, &failure) && failure.StatusCode == http.StatusTooManyRequests:
	return retryLater(failure.Message)
case err != nil:
	return err
}
```

`HttpClientError` also has the `ActionId` and `ActionStatus` of the action, where the SDK knows them, the
`ResponseBody` of an HTTP error, and a `Kind`: the name of the exception that the Python SDK raises.

Two errors match none of the six. When your own `context.Context` ends the call, you get its error
(`errors.Is(err, context.Canceled)`). When the result does not fit `out`, you get the decoding error: the action has
succeeded.

A failed database call is a `*datasets.AgentDbError`, described below. The same `errors.Is` and `errors.As` look
through it. A statement that the SDK or the database refuses is no failed call, and matches none of the six.

## Query a dataset

```go
import sq "github.com/Masterminds/squirrel"

rows, err := datasets.Execute(ctx, sq.Select("id", "amount").From("invoices").Where(sq.Eq{"status": "open"}))

tx := datasets.Transaction()
tx.Add(sq.Update("invoices").Set("status", "paid").Where(sq.Eq{"id": 7}), datasets.ExpectedRows(1))
err = tx.Commit(ctx)
```

A statement is written with squirrel, as the Python SDK's is written with SQLAlchemy. Write it as squirrel's own
documentation does, with no placeholder setting: the SDK sends it with Postgres placeholders (`$1`, `$2`). That goes
for an expression too, given as the whole statement: `sq.Expr("UPDATE invoices SET due = ? WHERE id = ?", due, 7)`.
`datasets.Execute`, `Tx.Add` and `datasets.Stream` all take one.

For a statement squirrel has no builder for (`WITH`, `UNION`), give SQL text with `$n` arguments to the same calls:

```go
rows, err := datasets.Execute(ctx, datasets.S(
	`WITH late AS (SELECT id FROM invoices WHERE due < $1) SELECT count(*) AS n FROM late`, time.Now()))
```

A failure is a `*datasets.AgentDbError`, with the SQLSTATE and statement index when the platform reported them:

```go
var dbErr *datasets.AgentDbError
if errors.As(err, &dbErr) && dbErr.Sqlstate == "23505" { // unique_violation
	return nil // the row is there already
}
```

A transaction is for one `Commit`. After one that sent it, whatever came back, another sends nothing and returns an
error that matches `datasets.ErrTxDone`, so a retry cannot write the rows twice. When no answer came (a timeout, a lost
connection, the end of your context), the transaction may have been committed: look before you build it again.

A plain placeholder needs no type for a comparison with a column. Write one where the value has nothing to be
compared with (`sq.Expr("now() - ?::interval", age)`), and use `::timestamptz`, not `::timestamp`, for a time with
a zone.

## Show progress

```go
logging.EmitText(ctx, "Fetched 30 of 120 events")
logging.EmitDebug(ctx, "cursor=abc123") // hidden unless the run's level is debug

id := logging.EmitToolUse(ctx, "RECONCILE", logging.DisplayTitle("Matching 12 invoices"), logging.Input(filter))
matched := reconcile(filter)
logging.EmitToolResult(ctx, id, matched, logging.Name("RECONCILE"))
```

A line or a block that does not arrive never fails the program: the call returns an `EmitLogResult`. The rules of the
run are on the context, so use the one these return:

```go
ctx, err := logging.ConfigureLogging(ctx, logging.Level(logging.LogLevelDebug)) // your own lines
ctx = logging.ConfigureAutoActionLogs(ctx, false)                               // the blocks of action calls
```

## Ask a person

A program cannot wait for a person. Asking ends it (marker line, exit 42), and the platform runs it again from the top
with the answer at the end of its command line:

```go
country := flag.String("country", "", "filled in by the platform")
flag.Parse()
if flag.NArg() > 0 { // package flag stops here, and would not see the --country of the re-run
	return fmt.Errorf("unexpected argument %q: give every input as a flag", flag.Arg(0))
}

answer, err := userinput.ParseUserInput(*country)
if err != nil {
	return err
}
if answer == nil { // the first run
	question, err := userinput.SelectOne("Pick a country", []userinput.InputOption{{Id: "us", Label: "US"}, {Id: "eu", Label: "EU"}})
	if err != nil {
		return err
	}
	userinput.RequestUserInput(ctx, []userinput.Request{question}, // does not return
		userinput.WithPostAction(userinput.ResumeScript([]string{"--country"})))
}
fmt.Println("chosen:", answer.SelectedOptionFor(0))
```

Take every input of such a program as a flag, or parse what follows the other arguments as well. The re-run's command is
the first run's with `--country ANSWER` after it, and package `flag` stops at the first argument that is not a flag: a
program started as `prog input.csv` would never see its answer, and would ask again on every run.

The re-run starts the same executable, so build the program: `go run` deletes its own when it ends.

## Skip the steps that already ran

A program that asks a person, or makes a call that needs approval, is run again from the top. A checkpoint keeps the
result of each step in a file, so the re-run goes past the ones that are done:

```go
cp, err := checkpoint.NewCheckpoint(ctx)
if err != nil {
	return err
}
invoice, err := checkpoint.Once(ctx, cp, "create invoice", func(ctx context.Context) (Invoice, error) {
	var out Invoice
	err := actionexecutor.Execute(ctx, "create_invoice", params, &out)
	return out, err
})
today, err := checkpoint.Value(cp, "today", func() string { return time.Now().Format(time.DateOnly) })
```

`checkpoint.Value` freezes a value such as a date, so that a call that waits for approval is the same call on the
re-run. `cp.Clear()` deletes the file.

## Where Go differs from Python

The wire is the same. These are the differences a caller can meet:

- `nil` params mean no params. Anything else must be a struct or a map, as Python takes a dict.
- A `float64` with no fraction is written as `5`, where Python writes `5.0`.
- An answer larger than 64 MiB is refused. Python reads any size.
- A `ZAMP_*` variable set to nothing counts as missing. Python sends an empty base URL, token or parent block id.
- A second `Commit` of a transaction returns `datasets.ErrTxDone`. Python sends the statements again when the same
  transaction object is entered a second time.
- `datasets.Stream` works on the statement's SQL text, so it cannot check that its key column is unique and NOT
  NULL, or that the statement has no ORDER BY, LIMIT or OFFSET of its own. Python checks these from the table's description. With
  a key that holds NULLs or repeats, rows are left out without an error.
- When the caller's `context.Context` is cancelled or runs out of time, the call returns the context's error
  (`errors.Is(err, context.Canceled)`), with the action's id when it was waiting for one. The action goes on at
  the platform, and its log block stays open.
- A connection is kept for the next call for one second; Python opens one for every request.
- A program that halts (for an approval or an answer) ends there and then: its deferred calls do not run. Python's
  `finally` blocks do.
- The logging rules are on the `context.Context`, and `ConfigureLogging`, `ConfigureAutoActionLogs` and
  `BindLoggingConfig` return the one to use. Python changes them in place.
- A shown `EmitText`, `EmitInfo`, `EmitDebug` or `EmitError` line, and the SDK's warnings about blocks, answers and
  checkpoints, also go to `log/slog`'s default logger: stderr, until the program sets another, and without debug lines.
  Python prints them to stdout. Both put the SDK's version on each line, as `sdk_version`.
- `EmitToolUse` with an input that JSON cannot hold sends nothing and logs why. Python raises.
- `EmitToolResult` shows bytes as their text, or in base64 when they are not text (Python: `b'...'`), and a value that
  JSON has no form for, such as a map with a NaN in it, as package `fmt` prints it (Python: JSON with `NaN`).
- `EmitLog` reads a level in any casing. Python's `emit_log` takes a `LogLevel` only.
- `RequestUserInputForPhase` is Python's `request_user_input` in a workflow, which Python recognises by its host. It is
  for Go code that runs a workflow's phases; the platform has no host for Go phases yet.
- A post-action comes from `ResumeScript` or `RunWorkflow`, and an option is an `InputOption`. Python also takes a
  dict or a tuple. An `InputOption` with an empty `Description` is sent without one.
- An answer is read as text. One that is not there is `""` or an empty list, where Python gives `None`; a number or a
  boolean is its text (`5`, `true`); an object or a list is `""`, where Python gives it as it came (`Responses` has it).
  A `"response"` that is not an object is passed over, where Python raises.
- The index of a question counts from 0. A negative one reads as no answer; in Python, -1 is the last one.
- `checkpoint.Once` and `checkpoint.Value` are functions, because a Go method cannot have a type parameter. A result
  comes back as its JSON, so an unexported field is lost, on the first run too.
- A result with a NaN, or with a number too large for a float, cannot be saved: the step has run and `checkpoint.Once`
  returns an error. Python saves it as `NaN` or `Infinity`, which Go cannot read.
- `HOME` set to nothing counts as not set, and the password database gives the home folder. Python reads it as `/`.
- Errors from the operating system and from reading JSON have Go's words (the text in brackets in "is not writable
  (...)", and why an answer or a result cannot be read).

## Test code that uses the SDK

`ztest.New(t)` starts a stub platform: register a handler per action, run your code with `p.Context(ctx)`, and
read back every request, log blocks (`emit_log`) and questions (`request_user_input`) included. `ztest.CaptureExit`
observes a program that halts for an approval or an answer: its exit code and what the SDK printed. Give a test of a
checkpoint a home of its own with `t.Setenv("HOME", t.TempDir())`.
