# Parity of the Python and the Go SDK

What each SDK has. The matrix is the short view; the names under it are what CI checks.

- `+` the SDK has it.
- `-` not yet. The pull request that first needs it in that language adds it (see `AGENTS.md`).
- `N/A` it does not belong in that language. The reason is in the names table.

A module in both languages changes in both in the same pull request. A Go name is Python's name in Go's
spelling (the rule is in `AGENTS.md`). The differences a caller can meet are listed at the end, under
[Where Go differs from Python](#where-go-differs-from-python).

## Feature matrix

<!-- matrix:start (written by `python3 tools/parity_check.py --write`; do not edit by hand) -->

### Actions

| Feature | Python | Go |
|---|:---:|:---:|
| Run a platform action: POST, poll, 5xx retries, approval halt | + | + |
| An action call shown as a block in the live message | + | + |
| Execution mode | + | + |
| Retry policy sent with every call | + | + |
| Explicit base URL and token | + | + |
| A failed call: the error's kind and text, the action statuses | + | + |
| The stage at which a call failed, with `errors.Is` | N/A | + |
| ActionsHub and gateway routes of an action call | + | N/A |

### Run context

| Feature | Python | Go |
|---|:---:|:---:|
| Channel context read from the run environment | + | + |
| Channel context bound in-process | + | N/A |
| Environment variable names | + | + |
| Execution host | + | + |
| The run's branch, eval trial and mock case | + | + |
| The run environment carried on a context.Context | N/A | + |

### Datasets

| Feature | Python | Go |
|---|:---:|:---:|
| Run one statement | + | + |
| Several statements in one transaction | + | + |
| Read in pages with a keyset cursor | + | + |
| Describe | + | + |
| Create and drop | + | + |
| Action names and defaults | + | + |
| The one error type, with SQLSTATE and statement index | + | + |
| Decode rows into structs | N/A | + |

### Logging

| Feature | Python | Go |
|---|:---:|:---:|
| Log blocks into the live message | + | + |
| Text lines by level | + | + |
| Tool-use and tool-result blocks | + | + |
| Log levels | + | + |
| Log control | + | + |
| Step capture for the host's log file | + | N/A |

### Asking a person

| Feature | Python | Go |
|---|:---:|:---:|
| Questions | + | + |
| Register and halt | + | + |
| What starts after the answer | + | + |
| Read the answer | + | + |
| End the phase | + | + |

### Checkpoints

| Feature | Python | Go |
|---|:---:|:---:|
| Resume a re-run without repeating steps | + | + |

### Mocks and evals

| Feature | Python | Go |
|---|:---:|:---:|
| Mocks | + | - |
| Evals | + | - |

### The rest

| Feature | Python | Go |
|---|:---:|:---:|
| SDK version | + | + |
| Temporal workflow and activity base classes | + | N/A |
| The SDK's own logger | + | N/A |
| A stub platform for tests | N/A | + |

<!-- matrix:end -->

## Names

One row per feature of the matrix, with its public names. `tools/parity_check.py` fails CI when a name below
does not exist, when a public Python name (the `__all__` of `zamp_sdk` and of each `zamp_sdk.<package>`, and
the functions and classes of a module a package exports, such as `db.datasets`) or an exported Go identifier
of a public package is in no row, or when the matrix above is not what these rows give. It checks names only:
a new keyword argument or method is carried across by the pull request's author and reviewer. Python names
drop the `zamp_sdk.` prefix; Go names are written as code writes them, `package.Name` (`datasets` is in
`go/db/datasets`, every other package in the folder of its name; the module root is `zamp`).

The status is `both`, `Python only: <reason>` or `Go only: <reason>`. `Python only: no Go code needs it yet`
is the `-` of the matrix; any other reason is its `N/A`.

### Actions

| Feature | Python | Go | Status |
|---|---|---|---|
| Run a platform action: POST, poll, 5xx retries, approval halt (exit 43) | `ActionExecutor`, `action_executor.ActionExecutor` | `actionexecutor.Execute`, `actionexecutor.ExecuteRaw`, `actionexecutor.Option`, `actionexecutor.Summary`, `actionexecutor.ActionStartToCloseTimeout` | both |
| An action call shown as a block in the live message (`ZAMP_AUTO_ACTION_LOGS`, `configure_auto_action_logs`, `execute(log_action=)`) | `logging.auto.open_action_log`, `logging.auto.close_action_log`, `logging.auto.fail_action_log` | `actionexecutor.LogAction` | both |
| Execution mode (SYNC, ASYNC and DURABLE are durable on the API route) | `ExecutionMode`, `action_executor.ExecutionMode` | `actionexecutor.ExecutionMode`, `actionexecutor.WithExecutionMode`, `actionexecutor.ExecutionModeSync`, `actionexecutor.ExecutionModeAsync`, `actionexecutor.ExecutionModeDurable`, `actionexecutor.ExecutionModeInline` | both |
| Retry policy sent with every call | `RetryPolicy` | `actionexecutor.RetryPolicy`, `actionexecutor.RetryPolicyDefault`, `actionexecutor.ActionRetryPolicy` | both |
| Explicit base URL and token (per-call options in both; the model is not a parameter) | `SdkConfig` | `actionexecutor.SdkConfig`, `actionexecutor.BaseUrl`, `actionexecutor.AuthToken` | both |
| A failed call: the error's kind and text, the action statuses | `action_executor.utils.HttpClientError`, `action_executor.constants.ActionStatus` | `actionexecutor.HttpClientError`, `actionexecutor.KindHttpClientError`, `actionexecutor.KindRuntimeError`, `actionexecutor.KindTimeoutError`, `actionexecutor.KindKeyError`, `actionexecutor.KindValueError`, `actionexecutor.ActionStatus`, `actionexecutor.ActionStatusRunning`, `actionexecutor.ActionStatusCompleted`, `actionexecutor.ActionStatusFailed`, `actionexecutor.ActionStatusCanceled`, `actionexecutor.ActionStatusTerminated`, `actionexecutor.ActionStatusTimedOut`, `actionexecutor.ActionStatusApprovalRequired` | both |
| The stage at which a call failed, with `errors.Is` | | `actionexecutor.ErrValidation`, `actionexecutor.ErrMissingConfig`, `actionexecutor.ErrRequestFailed`, `actionexecutor.ErrInvalidResponse`, `actionexecutor.ErrActionFailed`, `actionexecutor.ErrActionTimeout` | Go only: Python tells these apart by exception class |
| ActionsHub and gateway routes of an action call | `action_executor.routing.resolve_route` | | Python only: they dispatch in-process through an ActionsHub, which runs inside the platform's Python workers |

### Run context

| Feature | Python | Go | Status |
|---|---|---|---|
| Channel context read from the run environment | `ChannelContext`, `context.ChannelContext`, `ChannelType`, `context.ChannelType`, `ToolExecutionMode`, `context.ToolExecutionMode`, `context.resolve_channel_context`, `context.resolve_context` | `zampcontext.ChannelContext`, `zampcontext.ChannelType`, `zampcontext.ChannelTypeConversation`, `zampcontext.ChannelTypeTask`, `zampcontext.ToolExecutionMode`, `zampcontext.ToolExecutionModeSync`, `zampcontext.ToolExecutionModeAsync`, `zampcontext.ResolveChannelContext`, `zampcontext.ResolveContext` | both |
| Channel context bound in-process | `bind_channel_context`, `clear_channel_context`, `current_channel_context`, `context.bind_channel_context`, `context.clear_channel_context`, `context.current_channel_context` | | Python only: an ActionsHub workflow binds it, inside the platform's Python workers; on the API host, the only Go host, a bound value is never read |
| Environment variable names | `context.ENV_BASE_URL`, `context.ENV_AUTH_TOKEN`, `context.ENV_CHANNEL_TYPE`, `context.ENV_CHANNEL_ID`, `context.ENV_STREAMING_ID`, `context.ENV_MESSAGE_ID`, `context.ENV_TOOL_CALL_ID`, `context.ENV_RERUN_CHAIN_ID`, `context.ENV_RUN_ID`, `context.ENV_TOOL_EXECUTION_MODE`, `context.ENV_EXECUTION_HOST`, `context.ENV_BRANCH_ID`, `context.ENV_DB_BRANCH_MODE`, `context.ENV_ENVIRONMENT`, `context.ENV_EVAL_TRIAL_ID`, `context.ENV_MOCK_CASE_ID`, `context.ENV_LOG_LEVEL`, `context.ENV_LOG_ENABLED`, `context.ENV_AUTO_ACTION_LOGS` | `zampcontext.EnvBaseUrl`, `zampcontext.EnvAuthToken`, `zampcontext.EnvChannelType`, `zampcontext.EnvChannelId`, `zampcontext.EnvStreamingId`, `zampcontext.EnvMessageId`, `zampcontext.EnvToolCallId`, `zampcontext.EnvRerunChainId`, `zampcontext.EnvRunId`, `zampcontext.EnvToolExecutionMode`, `zampcontext.EnvExecutionHost`, `zampcontext.EnvBranchId`, `zampcontext.EnvDbBranchMode`, `zampcontext.EnvEnvironment`, `zampcontext.EnvEvalTrialId`, `zampcontext.EnvMockCaseId`, `zampcontext.EnvLogLevel`, `zampcontext.EnvLogEnabled`, `zampcontext.EnvAutoActionLogs` | both |
| Execution host (Go refuses actions_hub: that host is the platform's Python worker) | `context.ExecutionHost`, `context.current_execution_host` | `zampcontext.ExecutionHost`, `zampcontext.ExecutionHostApi`, `zampcontext.ExecutionHostActionsHub`, `zampcontext.CurrentExecutionHost` | both |
| The run's branch, eval trial and mock case | `context.current_branch_context`, `context.current_eval_trial_id`, `context.current_mock_case_id` | `zampcontext.CurrentBranchContext`, `zampcontext.CurrentEvalTrialId`, `zampcontext.CurrentMockCaseId` | both |
| The run environment carried on a context.Context | | `zampcontext.WithEnv`, `zampcontext.Env`, `zampcontext.Getenv` | Go only: Python reads os.environ; Go reads it through the context so a test or a program hosting several runs can supply it |

### Datasets

| Feature | Python | Go | Status |
|---|---|---|---|
| Run one statement (Go: a squirrel statement, or SQL text with $n arguments where squirrel has no builder; Python: SQLAlchemy) | `datasets`, `db.datasets`, `db.datasets.execute` | `datasets.Execute`, `datasets.Stmt`, `datasets.S`, `datasets.Row`, `datasets.Option`, `datasets.ExpectedRows`, `datasets.MaxResultRows`, `datasets.ExecutionMode`, `datasets.Statement` | both |
| Several statements in one transaction (Go: Add, then one Commit; Python: async with) | `db.datasets.transaction` | `datasets.Transaction`, `datasets.Tx`, `datasets.Result`, `datasets.ErrTxDone` | both |
| Read in pages with a keyset cursor | `db.datasets.stream` | `datasets.Stream`, `datasets.PageSize`, `datasets.Key` | both |
| Describe (Go: a Dataset; Python: a sqlalchemy.Table) | `db.datasets.table`, `db.datasets.tables` | `datasets.Table`, `datasets.Tables`, `datasets.Dataset`, `datasets.Column` | both |
| Create and drop (Go: DDL text; Python: a sqlalchemy.Table) | `db.datasets.create`, `db.datasets.drop` | `datasets.Create`, `datasets.IfExists`, `datasets.Drop` | both |
| Action names and defaults | `db.constants.ACTION_EXECUTE_SQL`, `db.constants.ACTION_DESCRIBE_DATASET`, `db.constants.ACTION_CREATE_DATASET`, `db.constants.ACTION_DROP_DATASET`, `db.constants.DEFAULT_PAGE_SIZE`, `db.constants.ID_COLUMN` | `datasets.ActionExecuteSql`, `datasets.ActionDescribeDataset`, `datasets.ActionCreateDataset`, `datasets.ActionDropDataset`, `datasets.DefaultPageSize`, `datasets.IdColumn` | both |
| The one error type, with SQLSTATE and statement index | `AgentDbError`, `db.AgentDbError` | `datasets.AgentDbError` | both |
| Decode rows into structs | | `datasets.DecodeRows` | Go only: Go rows are maps of JSON values; Python rows are already dicts of Python values |

### Logging

| Feature | Python | Go | Status |
|---|---|---|---|
| Log blocks into the live message | `emit_log`, `logging.emit_log`, `ContentBlock`, `logging.ContentBlock`, `logging.ContentBlockBase`, `ContentBlockType`, `logging.ContentBlockType`, `TextContentBlock`, `logging.TextContentBlock`, `ToolUseContentBlock`, `logging.ToolUseContentBlock`, `ToolResultContentBlock`, `logging.ToolResultContentBlock`, `EmitLogResult`, `logging.EmitLogResult` | `logging.EmitLog`, `logging.Level`, `logging.LevelOption`, `logging.ContentBlock`, `logging.ContentBlockBase`, `logging.ContentBlockType`, `logging.ContentBlockTypeText`, `logging.ContentBlockTypeToolUse`, `logging.ContentBlockTypeToolResult`, `logging.TextContentBlock`, `logging.ToolUseContentBlock`, `logging.ToolResultContentBlock`, `logging.EmitLogResult` | both |
| Text lines by level | `emit_text`, `emit_info`, `emit_debug`, `emit_error`, `logging.emit_text`, `logging.emit_info`, `logging.emit_debug`, `logging.emit_error` | `logging.EmitText`, `logging.EmitInfo`, `logging.EmitDebug`, `logging.EmitError` | both |
| Tool-use and tool-result blocks | `emit_tool_use`, `emit_tool_result`, `logging.emit_tool_use`, `logging.emit_tool_result` | `logging.EmitToolUse`, `logging.ToolUseOption`, `logging.DisplayTitle`, `logging.Input`, `logging.Id`, `logging.EmitToolResult`, `logging.ToolResultOption`, `logging.Name` | both |
| Log levels | `LogLevel`, `logging.LogLevel` | `logging.LogLevel`, `logging.LogLevelDebug`, `logging.LogLevelInfo`, `logging.LogLevelError`, `logging.LogLevel.Severity` | both |
| Log control (Go: the rules are on the context.Context; Python: in a context variable) | `LoggingConfig`, `logging.LoggingConfig`, `bind_logging_config`, `logging.bind_logging_config`, `configure_logging`, `logging.configure_logging`, `configure_auto_action_logs`, `logging.configure_auto_action_logs`, `logging.log_control.current_logging_config` | `logging.LoggingConfig`, `logging.NewLoggingConfig`, `logging.BindLoggingConfig`, `logging.ConfigureLogging`, `logging.ConfigureOption`, `logging.Enabled`, `logging.ConfigureAutoActionLogs`, `logging.CurrentLoggingConfig` | both |
| Step capture for the host's log file | `start_log_capture`, `drain_log_capture`, `logging.start_log_capture`, `logging.drain_log_capture`, `capture.start_log_capture`, `capture.drain_log_capture`, `capture.capture_active`, `capture.capture_step` | | Python only: the ActionsHub host drains it, inside the platform's Python workers; on the API host nothing does |

### Asking a person

| Feature | Python | Go | Status |
|---|---|---|---|
| Questions | `text_input`, `select_one`, `multiple_choice`, `InputOption`, `user_input.text_input`, `user_input.select_one`, `user_input.multiple_choice`, `user_input.InputOption` | `userinput.TextInput`, `userinput.SelectOne`, `userinput.MultipleChoice`, `userinput.InputOption`, `userinput.Request`, `userinput.QuestionOption`, `userinput.FilePath` | both |
| Register and halt (Go: a function for each form; Python tells them apart by the host. `RequestUserInputForPhase` is for Go code that runs a workflow's phases: the platform has no host for Go phases yet, so nothing calls it today) | `request_user_input`, `user_input.request_user_input` | `userinput.RequestUserInput`, `userinput.RequestUserInputForPhase`, `userinput.RequestOption`, `userinput.WithPostAction` | both |
| What starts after the answer | `resume_script`, `run_workflow`, `user_input.resume_script`, `user_input.run_workflow` | `userinput.PostAction`, `userinput.ResumeScript`, `userinput.ResumeOption`, `userinput.Command`, `userinput.Cwd`, `userinput.RunWorkflow`, `userinput.WorkflowOption`, `userinput.WorkflowParams` | both |
| Read the answer | `parse_user_input`, `user_input_from`, `UserInputResponse`, `user_input.parse_user_input`, `user_input.user_input_from`, `user_input.UserInputResponse` | `userinput.ParseUserInput`, `userinput.UserInputFrom`, `userinput.UserInputResponse`, `userinput.UserInputResponse.SelectedOptionFor`, `userinput.UserInputResponse.SelectedOptionsFor`, `userinput.UserInputResponse.TextFor`, `userinput.UserInputResponse.FilesFor`, `userinput.UserInputResponse.FilePathsFor` | both |
| End the phase | `AWAITING_USER_INPUT`, `user_input.AWAITING_USER_INPUT` | `userinput.AwaitingUserInput` | both |

### Checkpoints

| Feature | Python | Go | Status |
|---|---|---|---|
| Resume a re-run without repeating steps (Go: Once and Value are functions; Python: methods) | `Checkpoint`, `checkpoint.Checkpoint` | `checkpoint.Checkpoint`, `checkpoint.NewCheckpoint`, `checkpoint.Option`, `checkpoint.Key`, `checkpoint.Once`, `checkpoint.Value`, `checkpoint.Checkpoint.Clear` | both |

### Mocks and evals

| Feature | Python | Go | Status |
|---|---|---|---|
| Mocks | `mocks`, `mocks.mockable`, `mocks.MockFailedError` | | Python only: no Go code needs it yet |
| Evals | `evals`, `evals.observe`, `evals.read_trace`, `evals.TraceEntry` | | Python only: no Go code needs it yet |

### The rest

| Feature | Python | Go | Status |
|---|---|---|---|
| SDK version | `version.__version__` | `zamp.Version` | both |
| Temporal workflow and activity base classes | `BaseActivity`, `BaseWorkflow`, `workflows.BaseActivity`, `workflows.BaseWorkflow` | | Python only: they run inside the platform's Python workers |
| The SDK's own logger | `logger.get_logger` | | Python only: a structlog factory; Go's logging, userinput and checkpoint write to log/slog's default logger, with the same sdk_version on each line |
| A stub platform for tests | | `ztest.New`, `ztest.Start`, `ztest.Platform.Close`, `ztest.Platform`, `ztest.Handler`, `ztest.Request`, `ztest.Reply`, `ztest.OK`, `ztest.Failed`, `ztest.HTTPError`, `ztest.Token`, `ztest.CaptureExit`, `ztest.Exit` | Go only: Python tests patch ActionExecutor.execute with unittest.mock |

## Where Go differs from Python

The wire is the same, and so is the file of a checkpoint. A call is written like this in each:

| Python | Go |
|---|---|
| `from zamp_sdk.db import datasets` | `import "github.com/Zampfi/zamp-sdk/go/v2/db/datasets"` |
| `ActionExecutor.execute(...)` | `actionexecutor.Execute(...)` |
| `ExecutionMode.INLINE` | `actionexecutor.ExecutionModeInline` |
| `execute(..., max_result_rows=5)` | `datasets.Execute(..., datasets.MaxResultRows(5))` |
| `from zamp_sdk import user_input` | `import "github.com/Zampfi/zamp-sdk/go/v2/userinput"` |
| `Checkpoint(key="k")` | `checkpoint.NewCheckpoint(ctx, checkpoint.Key("k"))` |

`zamp_sdk.context` is `zampcontext`, so that it does not clash with Go's own `context`.

These are the differences a caller can meet.

Action calls:

- `nil` params mean no params. Anything else must be a struct or a map, as Python takes a dict.
- A `float64` with no fraction is written as `5`, where Python writes `5.0`.
- An answer larger than 64 MiB is refused. Python reads any size.
- A failed call is one type, `HttpClientError`. Its `Kind` is the name of the exception class that Python raises, and its
  message is that exception's text.
- A `ZAMP_*` variable set to nothing counts as missing. Python sends an empty base URL, token or parent block id.
- When the caller's `context.Context` is cancelled or runs out of time, the call returns the context's error
  (`errors.Is(err, context.Canceled)`), with the action's id when it was waiting for one. The action goes on at
  the platform, and its log block stays open.
- A connection is kept for the next call for one second; Python opens one for every request.
- A program that halts (for an approval or an answer) ends there and then: its deferred calls do not run. Python's
  `finally` blocks do.

Datasets:

- A second `Commit` of a transaction returns `datasets.ErrTxDone`. Python sends the statements again when the same
  transaction object is entered a second time.
- `datasets.Transaction` and `datasets.Stream` take every option, so `ExpectedRows` given to one of them is an error when
  it runs. Python's `transaction` and `stream` have no such argument.
- `datasets.Stream` works on the statement's SQL text, so it cannot check that its key column is unique and NOT
  NULL, or that the statement has no ORDER BY, LIMIT or OFFSET of its own. Python checks these from the table's
  description. With a key that holds NULLs or repeats, rows are left out without an error.

Logging:

- The logging rules are on the `context.Context`, and `ConfigureLogging`, `ConfigureAutoActionLogs` and
  `BindLoggingConfig` return the one to use. Python changes them in place.
- `NewLoggingConfig()` is Python's `LoggingConfig()`. The zero value `LoggingConfig{}` shows nothing.
- A shown `EmitText`, `EmitInfo`, `EmitDebug` or `EmitError` line, and the SDK's warnings about blocks, answers and
  checkpoints, also go to `log/slog`'s default logger: stderr, until the program sets another, and without debug lines.
  Python prints them to stdout. Both put the SDK's version on each line, as `sdk_version`.
- `EmitInfo` does what `EmitText` does. Python's `emit_info` also keeps the line in the run's log file, on an ActionsHub
  host.
- `EmitLog` reads a level in any casing. Python's `emit_log` takes a `LogLevel` only.
- `EmitLog`, `EmitToolUse` and `EmitToolResult` have no `auto`: in Python it marks the blocks that the SDK sends for an
  action call, and in Go `actionexecutor` sends those itself.
- `EmitToolUse` with an input that JSON cannot hold sends nothing and logs why. Python raises.
- `EmitToolResult` shows bytes as their text, or in base64 when they are not text (Python: `b'...'`), and a value that
  JSON has no form for, such as a map with a NaN in it, as package `fmt` prints it (Python: JSON with `NaN`).

Asking a person:

- `RequestUserInputForPhase` is Python's `request_user_input` in a workflow, which Python recognises by its host. It is
  for Go code that runs a workflow's phases; the platform has no host for Go phases yet.
- A post-action comes from `ResumeScript` or `RunWorkflow`, and an option is an `InputOption`. Python also takes a
  dict or a tuple. An `InputOption` with an empty `Description` is sent without one.
- An answer is read as text. One that is not there is `""` or an empty list, where Python gives `None`; a number or a
  boolean is its text (`5`, `true`); an object or a list is `""`, where Python gives it as it came (`Responses` has it).
  A `"response"` that is not an object is passed over, where Python raises.
- The index of a question counts from 0. A negative one reads as no answer; in Python, -1 is the last one.

Checkpoints:

- `checkpoint.Once` and `checkpoint.Value` are functions, because a Go method cannot have a type parameter. A result
  comes back as its JSON, so an unexported field is lost, on the first run too.
- A result with a NaN, or with a number too large for a float, cannot be saved: the step has run and `checkpoint.Once`
  returns an error. Python saves it as `NaN` or `Infinity`, which Go cannot read.
- `HOME` set to nothing counts as not set, and the password database gives the home folder. Python reads it as `/`.

Error texts:

- Errors from the operating system and from reading JSON have Go's words (the text in brackets in "is not writable
  (...)", and why an answer or a result cannot be read).
