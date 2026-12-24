# zamp-sdk for Go

The Go SDK for the Zamp platform: run platform actions, query datasets, show progress in the agent's live message, ask
a person, and pick up a program where it stopped. It needs the standard library and, for dataset statements,
[squirrel](https://github.com/Masterminds/squirrel).

[`../PARITY.md`](../PARITY.md) compares it with the Python SDK, name by name, and lists where the two differ.

```bash
go get github.com/Zampfi/zamp-sdk/go/v2@latest
```

Version `v2.2.0` is the tag `go/v2.2.0` of the repository.

## Packages

| Import, after `github.com/Zampfi/zamp-sdk/go/v2/` | What it is for |
|---|---|
| `actionexecutor` | Run a platform action |
| `db/datasets` | Query and change datasets |
| `logging` | Lines and tool blocks in the agent's live message |
| `userinput` | Ask a person and carry on with the answer |
| `checkpoint` | Skip the steps that already ran |
| `zampcontext` | The run's channel, branch, eval trial and mock case; the name keeps clear of Go's own `context` |
| `ztest` | A stub platform for tests |

## Configuration

Calls go to `ZAMP_BASE_URL` with `ZAMP_AUTH_TOKEN`, which the platform sets in every run (`actionexecutor.BaseUrl` /
`actionexecutor.AuthToken` override them per call). The run's channel, branch, eval trial and mock case come from the
other `ZAMP_*` variables.

## Call an action

```go
var out struct {
	Events []map[string]any `json:"events"`
}
err := actionexecutor.Execute(ctx, "google_calendar_list_events", map[string]any{"days": 7}, &out,
	actionexecutor.Summary("Fetching this week's events"))
```

Durable by default (POST, then poll); `actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline)`
answers in one round trip for actions the platform runs inline. A call that needs approval ends the program (marker
line, exit 43), and the platform runs it again once a person approves.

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
| `ErrActionFailed` | The action ran and ended in failure: FAILED, or stopped as CANCELED, TERMINATED or TIMED_OUT. It may have done part of its work. |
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
`ResponseBody` of an HTTP error, and a `Kind` that says what failed, such as `KindTimeoutError`.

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

A statement is written with squirrel. Write it as squirrel's own documentation does, with no placeholder setting: the
SDK sends it with Postgres placeholders (`$1`, `$2`). That goes for an expression too, given as the whole statement:
`sq.Expr("UPDATE invoices SET due = ? WHERE id = ?", due, 7)`.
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

## Test code that uses the SDK

`ztest.New(t)` starts a stub platform: register a handler per action, run your code with `p.Context(ctx)`, and
read back every request, log blocks (`emit_log`) and questions (`request_user_input`) included. `ztest.CaptureExit`
observes a program that halts for an approval or an answer: its exit code and what the SDK printed. Give a test of a
checkpoint a home of its own with `t.Setenv("HOME", t.TempDir())`.
