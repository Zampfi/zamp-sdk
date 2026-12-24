"""Run the conformance cases against the Python SDK (zamp_sdk importable: installed, or on PYTHONPATH).

    python python/conformance/conformance_test.py [cases dir or file ...]

Each case starts a stub platform that answers requests from the case's `responses` in order and
records them, runs one SDK call, and checks the requests, the result or error, the exit code, what
was printed and the checkpoint file against `expect`. go/conformance/conformance_test.go runs the same
cases against the Go SDK. The format is described in conformance/README.md. Exits 1 if any case fails.
"""

import asyncio
import contextlib
import io
import json
import os
import re
import sys
import tempfile
import threading
from datetime import timedelta
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import sqlalchemy as sa
from pydantic import BaseModel, TypeAdapter

import zamp_sdk
from zamp_sdk import ActionExecutor, Checkpoint, ExecutionMode, RetryPolicy, logging, user_input
from zamp_sdk.context import resolve_channel_context
from zamp_sdk.db import datasets
from zamp_sdk.user_input.user_input import _ask_and_end_phase

TOKEN = "conformance-token"
CASES_DIR = Path(__file__).resolve().parents[2] / "conformance" / "cases"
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


def configure_logging(settings):
    settings = dict(settings)
    if "auto_action_logs" in settings:
        logging.configure_auto_action_logs(settings.pop("auto_action_logs"))
    logging.configure_logging(**settings)


def project_emit(result):
    return {"ok": result.ok, "error": result.error}


def question_from(spec):
    file_path = spec.get("file_path")
    if spec["builder"] == "text_input":
        return user_input.text_input(spec["question"], file_path=file_path)
    builder = {"select_one": user_input.select_one, "multiple_choice": user_input.multiple_choice}[spec["builder"]]
    return builder(spec["question"], spec["options"], file_path=file_path)


def post_action_from(spec):
    if spec is None:
        return None
    if spec["builder"] == "resume_script":
        return user_input.resume_script(*spec.get("flags", []), command=spec.get("command"), cwd=spec.get("cwd"))
    return user_input.run_workflow(spec["workflow_name"], spec["code_directory_path"], spec.get("workflow_params"))


def project_answer(answer):
    return None if answer is None else {"responses": answer.responses}


def read_answer(answer, index):
    return {
        "selected_option": answer.selected_option_for(index),
        "selected_options": answer.selected_options_for(index),
        "text": answer.text_for(index),
        "files": answer.files_for(index),
        "file_paths": answer.file_paths_for(index),
    }


class ObjectWithId(BaseModel):
    id: int


async def once_each_on_its_own(key, steps):
    """Save each step at the same time, through a checkpoint of its own for the same run."""

    async def save(step, value):
        async def fn():
            await asyncio.sleep(0)
            return value

        await Checkpoint(key=key).once(step, fn)

    await asyncio.gather(*(save(step, value) for step, value in steps.items()))


async def run_checkpoint(key, ops):
    results = []
    checkpoint = Checkpoint(key=key)
    for op in ops:

        def step(op=op):
            if "error" in op:
                raise RuntimeError(op["error"])
            return op["value"]

        if op["op"] == "reopen":
            checkpoint = Checkpoint(key=key)
        elif op["op"] == "clear":
            checkpoint.clear()
        elif op["op"] == "value":
            results.append(checkpoint.value(op["step"], step))
        elif op["op"] == "once":
            results.append(await checkpoint.once(op["step"], step))
        elif op["op"] == "once_not_json":
            await checkpoint.once(op["step"], object)
        elif op["op"] == "once_each_on_its_own":
            await once_each_on_its_own(key, op["steps"])
        else:
            try:
                await checkpoint.once(op["step"], step)
            except RuntimeError as exc:
                results.append({"error": str(exc)})
    return results


async def run_call(call, url):
    kind = call["kind"]
    if "argv" in call:
        sys.argv = call["argv"]
    if "bind_logging_config" in call:
        config = call["bind_logging_config"]
        logging.bind_logging_config(None if config is None else logging.LoggingConfig(**config))
    if "configure" in call:
        configure_logging(call["configure"])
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
            action_start_to_close_timeout=timedelta(seconds=call["start_to_close_seconds"])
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
            log_action=call.get("log_action"),
            return_type=ObjectWithId if call.get("into_object_with_id") else None,
        )
    if kind == "emit":
        emit = {
            "text": logging.emit_text,
            "info": logging.emit_info,
            "debug": logging.emit_debug,
            "error": logging.emit_error,
        }[call["fn"]]
        return project_emit(await emit(call["content"]))
    if kind == "emit_log":
        block = TypeAdapter(logging.ContentBlock | None).validate_python(call["block"])
        return project_emit(await logging.emit_log(block, level=logging.LogLevel(call.get("level", "info"))))
    if kind == "emit_tool_use":
        return await logging.emit_tool_use(
            call["name"], display_title=call.get("display_title"), input=call.get("input"), id=call.get("id")
        )
    if kind == "emit_tool_result":
        return project_emit(await logging.emit_tool_result(call["id"], call["content"], name=call.get("name")))
    if kind == "channel_context":
        context = resolve_channel_context()
        return None if context is None else context.model_dump(mode="json", exclude_defaults=True)
    if kind == "db_execute":
        mode = ExecutionMode(call["mode"]) if call.get("mode") else None
        return await datasets.execute(
            py_statement(call["py"]),
            expected_rows=call.get("expected_rows"),
            max_result_rows=call.get("max_result_rows"),
            execution_mode=mode,
        )
    if kind == "db_transaction":
        async with datasets.transaction(max_result_rows=call.get("max_result_rows")) as tx:
            for st in call["statements"]:
                tx.add(py_statement(st["py"]), expected_rows=st.get("expected_rows"))
        return tx.results
    if kind == "db_table":
        return project_table(await datasets.table(call["name"]))
    if kind == "db_create":
        return project_table(await datasets.create(table_from(call["py"]), if_exists=call.get("if_exists", "error")))
    if kind == "db_drop":
        return await datasets.drop(call["name"])
    if kind == "db_stream":
        table = table_from(call["py"])
        pages = []
        async for page in datasets.stream(sa.select(table), page_size=call["page_size"], key=call.get("key", "id")):
            pages.append(page)
        return pages
    if kind in ("user_input_script", "user_input_phase"):
        # Python picks the form by the host. The phase form is called by its own name here, so that its
        # requests come to the stub: on its real host they go through that host's action gateway.
        ask = user_input.request_user_input if kind == "user_input_script" else _ask_and_end_phase
        questions = [question_from(q) for q in call["questions"]]
        return await ask(questions, post_action=post_action_from(call.get("post_action")))
    if kind == "parse_user_input":
        return project_answer(user_input.parse_user_input(call["value"]))
    if kind == "user_input_from":
        return project_answer(user_input.user_input_from(call["workflow_params"]))
    if kind == "user_input_reading":
        return read_answer(user_input.parse_user_input(call["value"]), call["index"])
    if kind == "checkpoint":
        return await run_checkpoint(call.get("key"), call["ops"])
    raise ValueError(f"unknown call kind {kind}")


# --- checking ----------------------------------------------------------------------------------


def match_text(want, got, path, captures, problems):
    """Match a placeholder ("<re:REGEX>", "<as:NAME>") or plain text."""
    if want.startswith("<re:"):
        if type(got) is not str or not re.fullmatch(want[4:-1], got):
            problems.append(f"{path}: {got!r} does not match {want}")
    elif want.startswith("<as:"):
        if captures.setdefault(want, got) != got:
            problems.append(f"{path}: {got!r} differs from the first {want}, {captures[want]!r}")
    elif type(got) is not str or want != got:
        problems.append(f"{path}: got {got!r}, want {want!r}")


def match(want, got, path, captures, problems):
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
                match(want[k], got[k], f"{path}.{k}", captures, problems)
        return
    if isinstance(want, list):
        if not isinstance(got, list) or len(got) != len(want):
            problems.append(f"{path}: got {got!r}, want {want!r}")
            return
        for i, (w, g) in enumerate(zip(want, got)):
            match(w, g, f"{path}[{i}]", captures, problems)
        return
    if type(want) is str:
        match_text(want, got, path, captures, problems)
        return
    if type(want) is not type(got) or want != got:
        problems.append(f"{path}: got {got!r}, want {want!r}")


def check_file(want, home, problems):
    path = home / want["path"]
    if want["content"] is None:
        if path.exists():
            problems.append(f"{want['path']} exists")
    elif not path.exists():
        problems.append(f"{want['path']} is missing; found {sorted(p.name for p in home.rglob('*') if p.is_file())}")
    elif path.read_text() != want["content"]:
        problems.append(f"{want['path']}: {path.read_text()!r}, want {want['content']!r}")


def check(expect, stub, home, outcome, error, exit_code, stdout, stderr):
    problems, captures = [], {}
    if "requests" in expect:
        wanted = expect["requests"]
        if len(stub.seen) != len(wanted):
            problems.append(
                f"got {len(stub.seen)} requests, want {len(wanted)}: {[(r['method'], r['path']) for r in stub.seen]}"
            )
        for i, (got, want) in enumerate(zip(stub.seen, wanted)):
            if (got["method"], got["path"]) != (want["method"], want["path"]):
                problems.append(f"request {i}: {got['method']} {got['path']}, want {want['method']} {want['path']}")
            for k, v in (want.get("headers") or {}).items():
                if got["headers"].get(k.lower()) != v:
                    problems.append(f"request {i} header {k} = {got['headers'].get(k.lower())!r}, want {v!r}")
            for k in want.get("absent_headers") or []:
                if k.lower() in got["headers"]:
                    problems.append(f"request {i} sent header {k}")
            if "body" in want:
                match(want["body"], got["body"], f"request {i} body", captures, problems)
    if "exit_code" in expect:
        if str(exit_code) != str(expect["exit_code"]):
            problems.append(f"exit code {exit_code}, want {expect['exit_code']}")
    elif exit_code is not None:
        problems.append(f"exited with {exit_code}")
    markers = [line for line in stdout.splitlines() if line.startswith(MARKER_PREFIX)]
    wanted_markers = expect.get("stdout_markers", [])
    if len(markers) != len(wanted_markers) or not all(re.fullmatch(w, m) for w, m in zip(wanted_markers, markers)):
        problems.append(f"stdout markers {markers!r}, want {wanted_markers!r}")
    if "stderr" in expect and stderr != expect["stderr"].replace("{base}", stub.url):
        problems.append(f"stderr {stderr!r}, want {expect['stderr']!r}")
    if "file" in expect:
        check_file(expect["file"], home, problems)
    if "error" in expect:
        want = expect["error"].replace("{base}", stub.url)
        if error is None:
            problems.append(f"no error, want {want!r}")
        elif want != "<any>":
            match_text(want, str(error), "error", captures, problems)
    elif error is not None:
        problems.append(f"unexpected error: {type(error).__name__}: {error}")
    elif "result" in expect:
        match(expect["result"], loads(json.dumps(outcome)), "result", captures, problems)
    return problems


def write_home(home, files):
    for name, content in files.items():
        path = home / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content)


def run_case(case, expect, home):
    for key in [k for k in os.environ if k.startswith("ZAMP_")]:
        del os.environ[key]
    os.environ["HOME"] = str(home)
    stub = Stub(case.get("responses", []))
    os.environ["ZAMP_BASE_URL"] = case.get("ambient_base_url", "{base}").replace("{base}", stub.url)
    os.environ["ZAMP_AUTH_TOKEN"] = TOKEN
    os.environ.update(case.get("env") or {})
    for key in case.get("unset_env") or []:
        os.environ.pop(key, None)
    write_home(home, case.get("home_files") or {})
    outcome = error = exit_code = None
    out, err = io.StringIO(), io.StringIO()
    try:
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            outcome = asyncio.run(run_call(case["call"], stub.url))
    except SystemExit as exc:
        exit_code = exc.code
    except Exception as exc:  # the case decides whether an error was expected
        error = exc
    problems = check(expect, stub, home, outcome, error, exit_code, out.getvalue(), err.getvalue())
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
            with tempfile.TemporaryDirectory() as home:
                problems = run_case(case, expected["expect"], Path(home))
            print(f"{'PASS' if not problems else 'FAIL'}  {path.stem}/{case['name']}")
            for problem in problems:
                print(f"      {problem}")
            failed += bool(problems)
    print(f"{total - failed}/{total} cases pass")
    sys.exit(1 if failed or not total else 0)


if __name__ == "__main__":
    main()
