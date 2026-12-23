# Conformance cases

One set of cases, run against both SDKs. A case gives a stub platform its answers and says what the
SDK must send and do; both SDKs must pass every case. A behaviour change lands with a case in the
same pull request.

The files are the modules both SDKs have: `platform` (action calls), `db` (datasets) and `context`. A
Python-only module has no cases here, only Python's own tests; the pull request that ports it to Go adds
its file and the call kinds it needs to both runners. The cases live here; each runner lives with its SDK.

    python python/conformance/conformance_test.py   # the Python SDK (zamp_sdk importable)
    cd go && go test ./conformance/           # the Go SDK

## Case format (`cases/<module>.json`: `{"about", "cases": [...]}`)

| Key | Meaning |
|---|---|
| `name` | Unique within the file. |
| `env` | `ZAMP_*` variables of the run. `ZAMP_BASE_URL` is the stub's URL and `ZAMP_AUTH_TOKEN` is `conformance-token` unless set here. |
| `unset_env` | Variables removed after `env` is applied. |
| `ambient_base_url` | `ZAMP_BASE_URL` points elsewhere; calls still go to the stub (explicit credentials). |
| `call` | One SDK call: `kind` plus its arguments (see the runners; `go` / `py` hold the language-specific SQL). |
| `responses` | The stub's answers, in order, whatever the path: `{"status", "body"}`. Past the last one it answers 599. |
| `expect.requests` | Every request, in order: `method`, `path`, `headers` (must equal), `absent_headers`, `body`. |
| `expect.result` | The call's return value as JSON. |
| `expect.error` | The error's exact text (`{base}` is the stub's URL; `<any>` accepts any error). |
| `expect.exit_code` | The process exit (approval 43). |
| `expect.stdout_markers` | Regexes, one per stdout line starting `__ZAMP_SDK_`, in order. |

In expected values, numbers compare by their literal text (`5` and `5.0` differ), object key order is
ignored, and `"<any>"` accepts any value.
