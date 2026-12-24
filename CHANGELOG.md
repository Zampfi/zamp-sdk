# Changelog

## Unreleased

- **Added: the Go SDK, in `go/`** (module `github.com/Zampfi/zamp-sdk/go/v2`): platform actions
  (`actionexecutor`), datasets (`db/datasets`), log blocks in the live message (`logging`), asking a person
  (`userinput`), resumable programs (`checkpoint`) and the run context (`zampcontext`), plus a stub platform for tests
  (`ztest`). These behave as in Python, and carry the Python names in Go's spelling. Dataset statements are written
  with squirrel, as Python's are with SQLAlchemy. Mocks and evals stay Python only until Go code needs them. Each
  release also tags `go/vX.Y.Z` with the same number. `spec/wire.yaml`, the shared cases in `conformance/` and
  `PARITY.md` keep the shared modules the same; the rule is in `AGENTS.md`.
- **Changed: a failed action to which the platform gives no reason reads `Action <id> TIMED_OUT: no reason given`**, where
  the text ended in `None`. This is a FAILED, CANCELED, TERMINATED or TIMED_OUT action whose `error` is null.
- **Breaking for git installs: the Python SDK moved into `python/`.** The package on PyPI is unchanged. An install
  from git now names the folder: `pip install "zamp-sdk @ git+https://github.com/Zampfi/zamp-sdk.git@<tag>#subdirectory=python"`,
  or in Poetry `zamp-sdk = {git = "...", rev = "<tag>", subdirectory = "python"}`. Tags before this release keep the
  old layout and install as before.
- **Added: a sandbox script stops when a tool call needs approval.** The platform refuses such a call with the new
  action status `APPROVAL_REQUIRED` and a `policy_result_id`. On every route (inline and durable poll) the SDK prints `__ZAMP_SDK_TOOL_APPROVAL__ {"policy_result_id", "action_name"}` and exits with code `43`, like
  `request_user_input`; the platform re-runs the script from the top after approval. `APPROVAL_REQUIRED` without a
  `policy_result_id` raises a plain `RuntimeError`. The status arrives as a normal response (`error: null`, human text
  in `message`), not as an error body.
- **Added: `rerun_chain_id` on action calls.** A script's `POST /actions` carries `ZAMP_RERUN_CHAIN_ID` (else
  `ZAMP_TOOL_CALL_ID`) as `rerun_chain_id`, omitted when neither is set, so the platform ties an approval to the run's
  re-run chain. The gateway and in-process routes do not send it.
- **Added: `zamp_sdk.Checkpoint`** makes a script resumable across those re-runs: `once(step, fn)`, `value(step, fn)`
  and `clear()`, backed by an atomically written JSON file in `~/.agent/checkpoints/` (writable on versioned homes, unlike the working directory; an unwritable directory raises in the constructor, before any step runs) keyed by `ZAMP_RERUN_CHAIN_ID` (else `ZAMP_TOOL_CALL_ID`). With no key at all it logs a warning and runs without resuming.
- **`text_input`, `select_one` and `multiple_choice` take `file_path=`**, an absolute path sent with the
  question so the user can open the file from the card. Without it the request is unchanged; a path that is not
  absolute raises `ValueError`.
- **`evals.read_trace()` reads the `not_rebuildable` outcome.** An external call whose answered reply cannot be rebuilt
  because a pinned file changed after the run is returned with `NotRebuildableOutcome{kind, message}` instead of failing
  to parse.
- **Breaking: `@mocks.mockable` gates on the mock case, not the eval trial.** It asks mocks only when
  `current_mock_case_id()` (env `ZAMP_MOCK_CASE_ID`, or `mock_case_id` on the executor's context) is set, sends
  `MockCall{case_id, name, input, output_schema, call_id}` as the `mock_call` action through `ActionExecutor` on
  every route (HTTP in a sandbox, the host's action gateway on the actions hub), and acts out the reply: `RunReal` runs
  the function, `Answered` returns `Returned`, raises `Raised`, or raises `MockFailedError` for `MockFailed`, any other
  reply, or an answered value that does not fit the return type. The reply models live in `zamp_sdk.mocks.models`. API calls send the case as `X-MOCK-CASE-ID`.
- **Credential names are matched after lowercasing and reading `-` and spaces as `_`, both as written and with
  camelCase boundaries split**, so `apiKey`, `APIkey`, `accessToken`, `passWord`, `x-authorization` and `X-Api-Key`
  are left out of mock inputs and traces.
  `credential` and `client_key` join the credential names, and `_apikey`, `_authorization`, `_credential` and
  `_client_key` join the credential suffixes.
  `signing_key`, `bearer`, `dsn` and `connection_string` join the credential names, matching what the platform's log sanitizer redacts.
- **Breaking: shared call helpers move to `zamp_sdk.decorated_calls`.** `zamp_sdk.evals.utils.arguments.arguments_to_trace` is
  now `zamp_sdk.decorated_calls.utils.arguments_without_credentials`; `zamp_sdk.constants` is now `zamp_sdk.decorated_calls.constants`.
- **Breaking: the mock and eval call helpers are removed, renamed or moved.** Moved with the same name, from
  `zamp_sdk.evals.utils` to `zamp_sdk.decorated_calls.utils`: `bind_arguments`, `new_call_id`, `raise_if_on_actions_hub`,
  `reject_generator`, `run_blocking`; and from `zamp_sdk.evals.constants` to `zamp_sdk.decorated_calls.constants`:
  `GENERATOR_FUNCTION_ERROR`, `SYNC_CALL_ON_ACTIONS_HUB_ERROR`, `PLACEHOLDER_CIRCULAR_VALUE`. Renamed, in
  `zamp_sdk.decorated_calls`: `call_eval_action` is `utils.call_platform_action`, `EVAL_ACTION_FAILED_ERROR` is
  `constants.PLATFORM_ACTION_FAILED_ERROR`, and `UNTRACED_*` is `UNSENT_*`. Removed: `MockCallInput`, and
  `answer_from_mock` and `build_mock_call_input` from `zamp_sdk.mocks.utils`; `as_return_type` and `build_exception`
  are no longer exported from `zamp_sdk.mocks.utils`.

## 2.1.0

- **Changed: the `zamp_sdk.db` helpers (`datasets.table/tables/execute/transaction/stream/create/drop`) default to
  `ExecutionMode.INLINE`** when no `execution_mode` is given on the API host (sandbox scripts, SDK programs); the ActionsHub host (zamp-executor) sends no default, as before. Pass `ExecutionMode.DURABLE` to opt out (long
  statements, retries). `ActionExecutor.execute`'s own default is unchanged: `None` there still means durable.

## 2.0.2

- **Fixed: `datasets` calls in a code workflow read the answer from inside the action gateway's envelope.** On the
  actions-hub host the gateway returns `{"id", "status", "result", "error"}`, and the bridge looked for its keys on the
  envelope. `datasets.table()` raised `dataset ... was not found, or you have no access to it` for a table that
  exists, and `datasets.execute()` returned `[]` without raising for a failed statement. The bridge now unwraps
  `result`, and a status other than `COMPLETED` raises `AgentDbError` with the platform's error, `sqlstate` and
  statement index.

## 2.0.1

- **Fixed: eval trial id is read from the flat metadata fields hosts bind, so mocks/observe work in the code
  executor.** `current_eval_trial_id()` looked for a nested `zamp_metadata_context` entry the executor never binds,
  so `@mocks.mockable` ran real bodies and `@evals.observe` saw no trial. `ZAMP_METADATA_CONTEXT_KEY` is removed.
- **Fixed: a mocked `raises` outcome for an exception class with required `__init__` arguments**
  (`httpx.HTTPStatusError`) raises that type, not `TypeError`. The class is built without `__init__` and `args` set
  to the message. When that is impossible, or the bare instance cannot render its message
  (`subprocess.CalledProcessError`), `MockFailedError` names the type.

## 2.0.0

- **Exports `mocks` from the package root.** Write `from zamp_sdk import mocks` and `@mocks.mockable(...)`; the
  code executor rejects `from zamp_sdk.mocks import mockable` (no submodule imports).
- **Adds `zamp_sdk.mocks.mockable(name)`.** Marks a mockable seam by name only; the mock key and reply
  come from server-side config. In a trial the call sends exactly `name`, `input` (the arguments by name),
  `output_schema` (the JSON schema of the return type, `None` without an annotation or when none can be built)
  and `call_id`. Outside a trial the function runs as written.
- **Breaking: the old wire names are gone.** A mocked call no longer sends `key`, `parent`, `args`,
  `invocation_id` or `description`.
- **Breaking: `evals.external_call` is removed**; use `mockable(name)` (it takes no `key_argument`).
- **Outcome kinds are `returned`, `raised` and `mock_failed`.** `mock_failed` is the only failure kind and
  raises `mocks.MockFailedError` (renamed from the old lookup error and moved out of `evals`); an exception type the
  process cannot load also raises it.
- **The mock action is `mock_call`** (was `eval_external_call`). For an `httpx.Response` return type the call sends
  `MockHttpResponse`'s JSON schema as `output_schema`. A mocked call's trace entry no longer has `parent`;
  observed steps keep it.
- `observe` is unchanged.

## 1.6.2

- **Step capture serializes each step once.** `drain_log_capture()` now returns a list of JSON strings
  (one per step) instead of dicts, serialized when the step is captured, so the host no longer
  re-serializes the whole log at the end of a run. Non-JSON values such as datetimes are
  stringified; a step that still cannot be serialized (e.g. a circular reference) is recorded as a
  short stand-in line with its `event`, `name`, `level` and `error` and a `capture_error` reason,
  without its payload, where before it was kept with its bad parts as strings.

## 1.6.1

- **Action inputs and results are no longer printed to stdout.** The `emit_tool_use` /
  `emit_tool_result` log lines (with `input_json` and the result `content`) are gone on every host.
  On an executor worker, stdout is a shared operator log. In a sandbox, the lines only repeated
  what the script already had, and a large result filled the agent's context. The blocks still
  reach the live message unchanged, and a failed call is still on record there (the closing block
  carries the error) and in the step buffer.
- **`emit_text` / `emit_info` / `emit_debug` / `emit_error` print to stdout only when the line is
  shown.** The stdout copy used to be printed before the level check, so `emit_debug` printed at
  the default level and every line printed with logging switched off.

## 1.6.0

- **Adds `ExecutionMode.DURABLE`.** Runs the action durably, with retries. `SYNC` and `ASYNC` are unchanged.
- **`ExecutionMode.INLINE` on the API route.** The SDK forwards `execution_mode: "INLINE"` in a
  single `POST /actions` and reads the result off the response instead of polling. The POST is never
  retried on a 5xx, since the action may already have run. The client waits for the action's
  timeout (the platform's 60s default when none is given) plus a 10s grace, so the platform's
  answer, `TIMED_OUT` included, arrives before the client gives up.
  Other modes send the same request as before.
- **`execute` checks its arguments before sending anything.** `action_start_to_close_timeout`
  must be positive, `execution_mode` must be a known mode (an exact string such as `"INLINE"` is
  accepted), `params` a dict with string keys, `action_retry_policy` a `RetryPolicy` (or a dict
  with all its fields) and `return_type` a class. A bad value raises a `ValueError`
  (Pydantic's `ValidationError`) instead of being sent or silently ignored.
- **Behaviour change:** `INLINE` on the API route used to be silently ignored. It is now honoured,
  and the platform answers 422 when the action is not opted in. The gateway route still ignores it.

## 1.5.1

- **An HTTP error carries the platform's message.** A 4xx or 5xx still raises `HttpClientError`
  with the response's own `status_code`, and its text still starts `HTTP <status> from <url>`;
  it now goes on with `: <message>` when the platform's JSON error body carries a `message`.
  So `POST /actions` refused for a rate limit reads `HTTP 429 from <url>: <who is over which
  limit, how long to wait>`. Nothing else changes: a 429 is raised at once and never retried
  (only a 5xx is), and a refusal reported in-band, such as a refused agent task's
  `error="RATE_LIMITED: ..."`, is returned as a result.

## 1.5.0

- **`zamp_sdk.evals`**: new public package for running a script inside an eval trial.
  - `@evals.external_call(name, key_argument=None)` answers the call from the trial's fixture.
  - `@evals.observe(name, key_argument=None)` runs the function and records what it returned or raised.
  - `evals.read_trace()` returns the trial's traced calls as `TraceEntry` values.
  - `FixtureLookupError` is raised when a call has no fixture left.
  - Outside a trial the decorators change nothing.
- **`zamp_sdk.context.current_eval_trial_id()`** reads the trial id; API-route calls in a trial send it as
  `X-EVAL-TRIAL-ID`.

## 1.4.0

- **`ChannelContext.tool_execution_mode` — whether a tool call runs in the agent's turn or in the
  background.** `ToolExecutionMode.SYNC` (the default) or `ToolExecutionMode.ASYNC`. Inside a
  background tool call the channel and `message_id` are still the conversation or task message
  the call started from, and `tool_call_id` is the background call's own id; the platform sets
  the mode and validates it wherever a context enters, so a caller cannot claim it.
  - **Backwards compatible both ways.** A context without the field is a sync one, so every
    existing caller and payload is unchanged; an older SDK that sees the field ignores it.
    The SDK only sends the field on an action request when it is `async`.
  - In a sandbox it arrives as the optional `ZAMP_TOOL_EXECUTION_MODE` variable, read by
    `resolve_context` when set. It is not one of the six channel variables that are all-or-none.

## 1.3.0

- **Actions run in the caller's branch.** A script running inside a branch now keeps its action
  calls — dataset queries, spawned tasks, file actions — in that branch instead of main. The
  runtime injects `ZAMP_BRANCH_ID` (with `ZAMP_DB_BRANCH_MODE` / `ZAMP_ENVIRONMENT`); the SDK sends
  them on every API-route call to that deployment as `X-BRANCH-ID` / `X-DB-BRANCH-MODE` /
  `X-ENVIRONMENT`. Nothing changes outside a branch: mode and environment are only sent with a
  branch id.
  - `zamp_sdk.context.current_branch_context()` returns the branch the process runs in
    (`{"branch_id", "db_branch_mode", "environment"}`, only the keys that are set; empty
    without a branch).
  - In-process (ActionsHub) callers need nothing: their workflow's metadata context already
    carries the branch.

## 1.2.0

- **The SDK logs action calls itself.** Every action dispatched over the API or the action
  gateway now emits its own `tool_use` / `tool_result` pair, so a script no longer has to
  mirror its own calls into the live message. Locally-registered ActionsHub actions are not
  logged — an in-process call on the worker that owns the action is plumbing, not a tool call
  the user is waiting on.
  - **Off by default**, so upgrading the SDK on its own changes nothing about what a running
    script produces. The platform turns it on.
  - **`summary=` is now the block's display title.** The one place to put a human-readable
    "what this call is doing"; without it the platform falls back to the action's configured
    display name.
  - `execute(..., log_action=True/False)` overrides the decision for one call.
  - **A script that also logs its own action calls will show two blocks for one call.** That is
    the old "mirror every action call" guidance, which is being removed: the SDK does it now, so
    delete the hand-written `emit_tool_use` / `emit_tool_result` pairs around action calls and
    keep `emit_*` for progress the action names do not convey.

- **`LoggingConfig` — one object that says how a run logs, carried with the run.** It holds the
  level, whether the script's own lines are shown at all, and whether the SDK logs action calls.
  A host binds it with `bind_logging_config()`; the code executor does so from its workflow
  input, so the platform, the executor and the authored code all agree without anyone reading
  ambient state.
  - That matters inside a workflow: an emit there is a recorded command, so a setting read from
    the environment could differ between the first execution and a replay and fail the run.
    Config on the input is recorded in history.
  - Optional everywhere. A run that started before the field existed replays without one and
    gets the defaults.
  - A plain process that was never given one — a sandbox script — assembles the same model
    from `ZAMP_LOG_LEVEL`, `ZAMP_LOG_ENABLED` and `ZAMP_AUTO_ACTION_LOGS`, in the same style
    the channel context already travels in. Each is read on its own, so an unset or malformed
    one costs that field's default and nothing else.

- **Log levels.** `emit_info`, `emit_debug` and `emit_error` alongside the existing `emit_text`,
  gated by `configure_logging(level=..., enabled=...)`. Default `INFO`, so `emit_debug` is the
  line you can leave in the code permanently and only see when you go looking.
  - `emit_text` is unchanged — an `INFO` line, exactly as before.
  - This gate governs **only** your own emits. Silencing them leaves the SDK's action logs
    running; `configure_auto_action_logs(False)` turns those off and leaves yours working.

- **Emitted blocks are no longer mirrored into the step buffer.** The buffer holds one entry per
  action call and nothing else; the blocks were always visible in the live message, and the copy
  only restated the action entries around it.

- **Failed action calls are captured.** A step entry now carries `error` instead of `output`
  when the call raised. Previously a failure was recorded nowhere — omitting exactly the call
  that a reader of a failed run is looking for.

## 1.1.2

- **`channel_context` is the only channel input.** `emit_log` and
  `request_user_input` no longer put a `context` object in an action's params. The
  platform stamps the channel into the params itself, from the verified execution
  token, and the actions now require it — a caller-supplied one was already not
  read. Nothing changes for callers: the context still reaches the platform as the
  request body's `channel_context`, attached by `ActionExecutor` as before.
  - `_emit_context()` is gone, along with the `context` key it filled.
  - `request_user_input` still reads `ZAMP_RUN_ID` to carry `run_id` on the
    post-action, so the platform can correlate the re-run.

## 1.1.1

- **Faster action polling.** The client poll loop sleeps its interval before the
  first `GET /actions/{id}`, so the previous 1.0s initial interval added a ~700ms
  dead wait on every fast action (agent-managed DB calls complete server-side in
  ~300ms). Lowered `POLL_INITIAL_INTERVAL_SECONDS` 1.0 → 0.1 and gentled
  `POLL_BACKOFF_COEFFICIENT` 2.0 → 1.5, so a ~300ms action now returns in ~0.5s
  instead of ~1.0s. Max interval (30s) and the 1h poll ceiling are unchanged.
  The POST-create retry-on-5xx path was split onto its own `POST_RETRY_*`
  constants (kept at the original 1.0s / ×2.0), so this poll tuning no longer
  accelerates retries into an already-failing create endpoint.

## 1.1.0

- **`zamp_sdk.db` — agent-managed database access for scripts.** Write ordinary
  SQLAlchemy; the SDK compiles it and ships it to the platform. No DSN, no
  connection and no credential reaches the script.
  - `datasets.table()` / `datasets.tables()` build live `sqlalchemy.Table` objects
    from the platform's schema, with no database connection. The plural form batches
    into one call.
  - `datasets.execute()` runs one statement; `datasets.transaction()` ships several
    as a single Postgres transaction; `datasets.stream()` pages large reads with a
    keyset cursor.
  - `datasets.create()` / `datasets.drop()` compile SQLAlchemy's `CreateTable` into
    the typed activities. `create()` returns the table carrying the auto-injected
    `id`, which is the object to build expressions from.
  - `AgentDbError` carries `sqlstate` and `statement_index` from the platform.
    `TimeoutError` propagates unwrapped, since the statement may have committed.
- Adds `sqlalchemy ^2.0` as a dependency.

## 0.0.1

- Initial release
- `ActionExecutor.execute()` for running actions via the Zamp HTTP API
- `RetryPolicy` model for configuring action retry behaviour
- Exponential-backoff polling for action results
- Support for explicit `base_url`/`auth_token` or `ZAMP_BASE_URL`/`ZAMP_AUTH_TOKEN` env vars
