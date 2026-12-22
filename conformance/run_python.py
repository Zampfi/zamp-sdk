"""Run the conformance cases against the Python SDK (zamp_sdk importable: installed, or on PYTHONPATH).

    python conformance/run_python.py [cases dir or file ...]

Each case starts a stub platform that answers requests from the case's `responses` in order and
records them, runs one SDK call, and checks the requests, the result or error, the exit code and
the stdout marker lines against `expect`. go/conformance/conformance_test.go runs the same cases
against the Go SDK. The format is described in conformance/README.md. Exits 1 if any case fails.
"""

import asyncio
import contextlib
import io
import json
import os
import re
import sys
import threading
from datetime import timedelta
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import sqlalchemy as sa
import zamp_sdk
from zamp_sdk import ActionExecutor, ExecutionMode, RetryPolicy
from zamp_sdk.context import resolve_channel_context
from zamp_sdk.db import datasets

TOKEN = "conformance-token"
CASES_DIR = Path(__file__).resolve().parent / "cases"
MARKER_PREFIX = "__ZAMP_SDK_"


class Num(str):
    """A JSON number kept as its literal text, so 5 and 5.0 differ."""


def loads(text):
    return json.loads(text, parse_int=Num, parse_float=Num)


# --- the stub platform -------------------------------------------------------------------------


class Stub:
    def __init__(self, responses):
        self.responses = responses
        self.seen = []
        stub = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def _serve(self):
                length = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(length) if length else b""
                stub.seen.append(
                    {
                        "method": self.command,
                        "path": self.path,
                        "headers": {k.lower(): v for k, v in self.headers.items()},
                        "body": loads(raw) if raw else None,
                    }
                )
                i = len(stub.seen) - 1
                if i >= len(stub.responses):
                    self.send_response(599)
                    self.send_header("Content-Length", "0")
                    self.end_headers()
                    return
                answer = stub.responses[i]
                data = json.dumps(answer["body"]).encode()
                self.send_response(answer["status"])
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            do_GET = _serve
            do_POST = _serve

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self):
        self.server.shutdown()
        self.server.server_close()


# --- calls -------------------------------------------------------------------------------------


def table_from(spec):
    columns = [
        sa.Column(
            c["name"],
            getattr(sa, c["type"])(),
            primary_key=c.get("primary_key", False),
            nullable=c.get("nullable", True),
        )
        for c in spec["columns"]
    ]
    return sa.Table(spec["name"], sa.MetaData(), *columns)


def py_statement(py):
    statement = sa.text(py["text"])
    return statement.bindparams(**py["binds"]) if py.get("binds") else statement


def project_table(table):
    return {
        "name": table.name,
        "columns": [c.name for c in table.columns],
        "primary_key": [c.name for c in table.primary_key.columns],
    }


async def run_call(call, url):
    kind = call["kind"]
    if kind == "action":
        explicit = call.get("explicit_credentials", True)
        retry = call.get("retry_policy")
        return await ActionExecutor.execute(
            call["action"],
            call["params"],
            base_url=url if explicit else None,
            auth_token=TOKEN if explicit else None,
            summary=call.get("summary"),
            execution_mode=ExecutionMode(call["mode"]) if call.get("mode") else None,
            action_start_to_close_timeout=timedelta(
                seconds=call["start_to_close_seconds"]
            )
            if "start_to_close_seconds" in call
            else None,
            action_retry_policy=RetryPolicy(
                initial_interval=timedelta(seconds=retry["initial_interval_seconds"]),
                maximum_attempts=retry["maximum_attempts"],
                maximum_interval=timedelta(seconds=retry["maximum_interval_seconds"]),
                backoff_coefficient=retry["backoff_coefficient"],
            )
            if retry
            else None,
        )
    if kind == "channel_context":
        context = resolve_channel_context()
        return (
            None
            if context is None
            else context.model_dump(mode="json", exclude_defaults=True)
        )
    if kind == "db_execute":
        mode = ExecutionMode(call["mode"]) if call.get("mode") else None
        return await datasets.execute(
            py_statement(call["py"]),
            expected_rows=call.get("expected_rows"),
            max_result_rows=call.get("max_result_rows"),
            execution_mode=mode,
        )
    if kind == "db_transaction":
        async with datasets.transaction(
            max_result_rows=call.get("max_result_rows")
        ) as tx:
            for st in call["statements"]:
                tx.add(py_statement(st["py"]), expected_rows=st.get("expected_rows"))
        return tx.results
    if kind == "db_table":
        return project_table(await datasets.table(call["name"]))
    if kind == "db_create":
        return project_table(
            await datasets.create(
                table_from(call["py"]), if_exists=call.get("if_exists", "error")
            )
        )
    if kind == "db_drop":
        return await datasets.drop(call["name"])
    if kind == "db_stream":
        table = table_from(call["py"])
        pages = []
        async for page in datasets.stream(
            sa.select(table), page_size=call["page_size"], key=call.get("key", "id")
        ):
            pages.append(page)
        return pages
    raise ValueError(f"unknown call kind {kind}")


# --- checking ----------------------------------------------------------------------------------


def match(want, got, path, problems):
    if want == "<any>":
        return
    if isinstance(want, dict):
        if not isinstance(got, dict):
            problems.append(f"{path}: got {got!r}, want an object")
            return
        if set(want) != set(got):
            problems.append(f"{path}: keys {sorted(got)} differ from {sorted(want)}")
        for k in want:
            if k in got:
                match(want[k], got[k], f"{path}.{k}", problems)
        return
    if isinstance(want, list):
        if not isinstance(got, list) or len(got) != len(want):
            problems.append(f"{path}: got {got!r}, want {want!r}")
            return
        for i, (w, g) in enumerate(zip(want, got)):
            match(w, g, f"{path}[{i}]", problems)
        return
    if type(want) is not type(got) or want != got:
        problems.append(f"{path}: got {got!r}, want {want!r}")


def check(expect, stub, outcome, error, exit_code, stdout):
    problems = []
    if "requests" in expect:
        wanted = expect["requests"]
        if len(stub.seen) != len(wanted):
            problems.append(
                f"got {len(stub.seen)} requests, want {len(wanted)}: {[(r['method'], r['path']) for r in stub.seen]}"
            )
        for i, (got, want) in enumerate(zip(stub.seen, wanted)):
            if (got["method"], got["path"]) != (want["method"], want["path"]):
                problems.append(
                    f"request {i}: {got['method']} {got['path']}, want {want['method']} {want['path']}"
                )
            for k, v in (want.get("headers") or {}).items():
                if got["headers"].get(k.lower()) != v:
                    problems.append(
                        f"request {i} header {k} = {got['headers'].get(k.lower())!r}, want {v!r}"
                    )
            for k in want.get("absent_headers") or []:
                if k.lower() in got["headers"]:
                    problems.append(f"request {i} sent header {k}")
            if "body" in want:
                match(want["body"], got["body"], f"request {i} body", problems)
    if "exit_code" in expect:
        if str(exit_code) != str(expect["exit_code"]):
            problems.append(f"exit code {exit_code}, want {expect['exit_code']}")
    elif exit_code is not None:
        problems.append(f"exited with {exit_code}")
    markers = [line for line in stdout.splitlines() if line.startswith(MARKER_PREFIX)]
    wanted_markers = expect.get("stdout_markers", [])
    if len(markers) != len(wanted_markers) or not all(
        re.fullmatch(w, m) for w, m in zip(wanted_markers, markers)
    ):
        problems.append(f"stdout markers {markers!r}, want {wanted_markers!r}")
    if "error" in expect:
        want = expect["error"].replace("{base}", stub.url)
        if error is None:
            problems.append(f"no error, want {want!r}")
        elif want != "<any>" and str(error) != want:
            problems.append(f"error: got {str(error)!r}, want {want!r}")
    elif error is not None:
        problems.append(f"unexpected error: {type(error).__name__}: {error}")
    elif "result" in expect:
        match(expect["result"], loads(json.dumps(outcome)), "result", problems)
    return problems


def run_case(case, expect):
    for key in [k for k in os.environ if k.startswith("ZAMP_")]:
        del os.environ[key]
    stub = Stub(case.get("responses", []))
    os.environ["ZAMP_BASE_URL"] = case.get("ambient_base_url") or stub.url
    os.environ["ZAMP_AUTH_TOKEN"] = TOKEN
    os.environ.update(case.get("env") or {})
    for key in case.get("unset_env") or []:
        os.environ.pop(key, None)
    outcome = error = exit_code = None
    out = io.StringIO()
    try:
        with contextlib.redirect_stdout(out):
            outcome = asyncio.run(run_call(case["call"], stub.url))
    except SystemExit as exc:
        exit_code = exc.code
    except Exception as exc:  # the case decides whether an error was expected
        error = exc
    problems = check(expect, stub, outcome, error, exit_code, out.getvalue())
    stub.close()
    return problems


def main():
    paths = [Path(p) for p in sys.argv[1:]] or [CASES_DIR]
    files = sorted(f for p in paths for f in ([p] if p.is_file() else p.glob("*.json")))
    print(f"zamp_sdk {zamp_sdk.__version__} from {os.path.dirname(zamp_sdk.__file__)}")
    total = failed = 0
    for path in files:
        text = path.read_text()
        # The call and the stub's answers as Python values; the expectations with numbers as literals.
        for case, expected in zip(json.loads(text)["cases"], loads(text)["cases"]):
            total += 1
            problems = run_case(case, expected["expect"])
            print(f"{'PASS' if not problems else 'FAIL'}  {path.stem}/{case['name']}")
            for problem in problems:
                print(f"      {problem}")
            failed += bool(problems)
    print(f"{total - failed}/{total} cases pass")
    sys.exit(1 if failed or not total else 0)


if __name__ == "__main__":
    main()
