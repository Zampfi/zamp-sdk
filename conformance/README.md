# Conformance cases

One set of cases, run against both SDKs. A case gives a stub platform its answers and says what the
SDK must send and do; both SDKs must pass every case. A behaviour change lands with a case in the
same pull request.

The files are the modules both SDKs have: `platform` (action calls), `datasets`, `context`, `logging` (with the
blocks that show an action call), `user_input` and `checkpoint`. A Python-only module has no cases here, only
Python's own tests; the pull request that ports it to Go adds its file and the call kinds it needs to both
runners. The cases live here; each runner lives with its SDK.

    python python/conformance/conformance_test.py   # the Python SDK (zamp_sdk importable)
    cd go && go test ./conformance/           # the Go SDK

## Case format (`cases/<module>.json`: `{"about", "cases": [...]}`)

| Key | Meaning |
|---|---|
| `name` | Unique within the file. |
| `env` | `ZAMP_*` variables of the run. `ZAMP_BASE_URL` is the stub's URL and `ZAMP_AUTH_TOKEN` is `conformance-token` unless set here. |
| `unset_env` | Variables removed after `env` is applied. |
| `ambient_base_url` | `ZAMP_BASE_URL` is this (`{base}` is the stub's URL); calls still go to the stub (explicit credentials). |
| `home_files` | Files under the run's own `HOME` before the call: path to content. |
| `call` | One SDK call: `kind` plus its arguments (see the runners; `go` / `py` hold the language-specific SQL). `bind_logging_config` and `configure` are the logging rules the program sets first; `argv` is its command line after the interpreter (Python) or the executable (Go). |
| `responses` | The stub's answers, in order, whatever the path: `{"status", "body"}`. Past the last one it answers 599. |
| `expect.requests` | Every request, in order: `method`, `path`, `headers` (must equal), `absent_headers`, `body`. |
| `expect.result` | The call's return value as JSON. |
| `expect.error` | The error's exact text (`{base}` is the stub's URL), or `<any>` or `<re:REGEX>`. |
| `expect.exit_code` | The process exit (approval 43, a question to a person 42, a question that could not be registered 1). |
| `expect.stdout_markers` | Regexes, one per stdout line starting `__ZAMP_SDK_`, in order. |
| `expect.stderr` | The exact text on stderr (`{base}` is the stub's URL). |
| `expect.file` | `{"path", "content"}`: a file under the run's own `HOME` and its exact content; `null` when it must not exist. |

In expected values, numbers compare by their literal text (`5` and `5.0` differ), object key order is
ignored, and there are three placeholders: `"<any>"` accepts any value, `"<re:REGEX>"` a text that matches in
full, and `"<as:NAME>"` any value the first time and the same value every time after (the id of a block).
