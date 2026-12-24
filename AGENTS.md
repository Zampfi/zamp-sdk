# zamp-sdk: the rule for agents and people

This repository holds two SDKs: `python/` (`zamp-sdk` on PyPI) and `go/` (module
`github.com/Zampfi/zamp-sdk/go/v2`). Python has every module. Go has them too, except mocks, evals and what
runs only inside the platform's Python workers. Where a module is in both, the two must behave the same: Python's
behaviour is the reference, and Go copies its quirks rather than fixing them, unless both change together.

## Which SDK a change goes in

- **A module in both languages changes in both, in one pull request.**
- **A module in one language changes there only**, and has a row in `PARITY.md` that says `Python only: <reason>` or
  `Go only: <reason>`. The same goes for one behaviour of a shared module (Python captures a run's steps for its
  ActionsHub host; Go does not).
- **When Go first needs a Python-only module, port it in that pull request**, together with its shared cases in
  `conformance/cases/`, its keys in `go/spec_test.go` (out of `pythonOnly`), and its `PARITY.md` rows turned to `both`.
  Until then it stays Python only.
- Code that only programs written in Go can run lives in the Go SDK only, with a `Go only` row in `PARITY.md`.

## What a change to a module in both languages updates

- A change to behaviour (a request, an answer's reading, an error text, an exit code, a marker) adds or updates a case
  in `conformance/cases/` that both SDKs pass. A shared case must run on both, so a one-language module has its tests
  in its own SDK only.
- A change to a wire constant (route, header, environment name, status, exit code, marker, retry or polling value,
  action name) changes `spec/wire.yaml` and each SDK that uses it; each SDK's spec test checks it.
- A public name added, renamed or removed in either SDK updates the names tables of `PARITY.md`; then
  `python3 tools/parity_check.py --write` refreshes the feature matrix at its top.
- A Go name is Python's name in Go's spelling: capitals instead of underscores and nothing else changed
  (`resolve_context` is `ResolveContext`, `base_url` is `BaseUrl`, not `BaseURL`); a package is lowercase without
  underscores (`action_executor` is `actionexecutor`); a class member carries its class (`ExecutionMode.INLINE` is
  `ExecutionModeInline`); a constructor `Thing(...)` is `NewThing(...)`; a keyword argument is an option function of
  the same name. Only a clash with another Go name is a reason to differ, and the name's comment says so.
- Go uses the standard library and one more module, squirrel: dataset statements are written with it, as Python's
  are with SQLAlchemy. Its module path keeps `/v2` (Go's rule for major version 2 and up).
- One version for both: a release tags `X.Y.Z` (Python, from `python/pyproject.toml`) and `go/vX.Y.Z` on the same
  commit (`.github/workflows/version-bump.yml`).

## Run every check locally

```bash
# Python SDK
cd python && poetry install --with dev
poetry run ruff check . && poetry run ruff format --check . && poetry run mypy zamp_sdk && poetry run pytest
cd ..
# Go SDK (the linters, then the unit tests, the spec test and the Go conformance runner; statement coverage is at
# least 80%, as in Python)
cd go && test -z "$(gofmt -l .)" && go vet ./... && go run honnef.co/go/tools/cmd/staticcheck@v0.5.1 ./...
go test ./... -count=1 -coverpkg=./... -coverprofile=/tmp/go-coverage.out && go tool cover -func=/tmp/go-coverage.out | tail -1
cd ..
# Conformance on the Python SDK, and the parity table
(cd python && poetry run python conformance/conformance_test.py)
python3 tools/parity_check.py
# Repository hooks (for Go: gofmt and go vet, so Go has to be installed)
(cd python && poetry run pre-commit run --all-files)
```

CI runs the same: `.github/workflows/ci.yml` (Python), `.github/workflows/go-and-parity.yml` (Go, both conformance
runners, the parity check).
