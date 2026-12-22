"""spec/wire.yaml is the wire contract both SDKs speak; this asserts the Python SDK's constants equal
it (go/spec_test.go does the same for the Go SDK). Every key of the file must be checked here."""

import inspect
from pathlib import Path

import yaml

from zamp_sdk import context
from zamp_sdk.action_executor import ExecutionMode, action_executor
from zamp_sdk.action_executor import constants as ae
from zamp_sdk.action_executor.models import retry_policy
from zamp_sdk.action_executor.utils.http_client import HttpClient
from zamp_sdk.checkpoint import constants as checkpoint
from zamp_sdk.context import ExecutionHost
from zamp_sdk.db import constants as db
from zamp_sdk.decorated_calls import constants as decorated
from zamp_sdk.logging import constants as logging
from zamp_sdk.user_input import constants as user_input
from zamp_sdk.user_input import user_input as user_input_module

SPEC = Path(__file__).resolve().parents[2] / "spec" / "wire.yaml"


def flatten(tree, prefix=""):
    out = {}
    for key, value in tree.items():
        if isinstance(value, dict):
            out.update(flatten(value, f"{prefix}{key}."))
        else:
            out[f"{prefix}{key}"] = value
    return out


def python_values():
    executor_source = inspect.getsource(action_executor)
    return {
        # The route and the auth header are literals in the executor, not constants.
        "routes.actions": "/actions" if executor_source.count('"/actions"') == 2 else None,
        "routes.action": "/actions/{id}" if 'client.get(f"/actions/{action_id}")' in executor_source else None,
        "headers.authorization": "Authorization" if '"Authorization": f"Bearer' in executor_source else None,
        "headers.branch_id": ae.BRANCH_HEADERS["branch_id"],
        "headers.db_branch_mode": ae.BRANCH_HEADERS["db_branch_mode"],
        "headers.environment": ae.BRANCH_HEADERS["environment"],
        "headers.eval_trial_id": ae.EVAL_TRIAL_ID_HEADER,
        "headers.mock_case_id": ae.MOCK_CASE_ID_HEADER,
        **{f"env.{name[4:].lower()}": getattr(context, name) for name in context.__all__ if name.startswith("ENV_")},
        **{f"execution_hosts.{h.value}": h.value for h in ExecutionHost},
        **{f"statuses.{s.name.lower()}": s.value for s in ae.ActionStatus},
        **{f"execution_modes.{m.name.lower()}": m.value for m in ExecutionMode},
        "exit_codes.tool_approval": ae.SDK_TOOL_APPROVAL_EXIT_CODE,
        "exit_codes.user_input": user_input.SDK_USER_INPUT_EXIT_CODE,
        "exit_codes.user_input_failed": 1 if "sys.exit(1)" in inspect.getsource(user_input_module) else None,
        "markers.tool_approval": ae.SDK_TOOL_APPROVAL_MARKER,
        "markers.user_input": user_input.SDK_USER_INPUT_MARKER,
        "request.timeout_seconds": inspect.signature(HttpClient.__init__).parameters["timeout"].default,
        "polling.initial_interval_seconds": ae.POLL_INITIAL_INTERVAL_SECONDS,
        "polling.backoff_coefficient": ae.POLL_BACKOFF_COEFFICIENT,
        "polling.max_interval_seconds": ae.POLL_MAX_INTERVAL_SECONDS,
        "polling.timeout_seconds": ae.POLL_TIMEOUT_SECONDS,
        "post_retry.initial_interval_seconds": ae.POST_RETRY_INITIAL_INTERVAL_SECONDS,
        "post_retry.backoff_coefficient": ae.POST_RETRY_BACKOFF_COEFFICIENT,
        "post_retry.max_interval_seconds": ae.POST_RETRY_MAX_INTERVAL_SECONDS,
        "post_retry.timeout_seconds": ae.POST_RETRY_TIMEOUT_SECONDS,
        "inline.server_default_timeout_seconds": ae.INLINE_SERVER_DEFAULT_TIMEOUT_SECONDS,
        "inline.response_grace_seconds": ae.INLINE_RESPONSE_GRACE_SECONDS,
        "retry_policy_default.initial_interval_seconds": retry_policy.DEFAULT_RETRY_INITIAL_INTERVAL.total_seconds(),
        "retry_policy_default.maximum_attempts": retry_policy.DEFAULT_RETRY_MAXIMUM_ATTEMPTS,
        "retry_policy_default.maximum_interval_seconds": retry_policy.DEFAULT_RETRY_MAXIMUM_INTERVAL.total_seconds(),
        "retry_policy_default.backoff_coefficient": retry_policy.DEFAULT_RETRY_BACKOFF_COEFFICIENT,
        "actions.emit_log": logging.EMIT_LOG_ACTION_NAME,
        "actions.request_user_input": user_input.REQUEST_USER_INPUT_ACTION,
        "actions.mock_call": decorated.MOCK_CALL_ACTION_NAME,
        "actions.eval_observed_step": decorated.EVAL_OBSERVED_STEP_ACTION_NAME,
        "actions.eval_read_trace": decorated.EVAL_READ_TRACE_ACTION_NAME,
        "actions.agent_db_execute_sql": db.ACTION_EXECUTE_SQL,
        "actions.agent_db_describe_dataset": db.ACTION_DESCRIBE_DATASET,
        "actions.agent_db_create_dataset": db.ACTION_CREATE_DATASET,
        "actions.agent_db_drop_dataset": db.ACTION_DROP_DATASET,
        "user_input.post_action_resume_script": user_input.POST_ACTION_RESUME_SCRIPT,
        "user_input.post_action_run_code_executor_workflow": user_input.POST_ACTION_RUN_CODE_EXECUTOR_WORKFLOW,
        "user_input.workflow_params_key": user_input.USER_INPUT_WORKFLOW_PARAMS_KEY,
        "user_input.awaiting_user_input_key": user_input.AWAITING_USER_INPUT_KEY,
        "logging.emit_id_prefix": logging.EMIT_ID_PREFIX,
        "logging.default_level": logging.DEFAULT_LEVEL.value,
        **{f"logging.level_severity.{level.value}": severity for level, severity in logging.LOG_LEVEL_SEVERITY.items()},
        "logging.non_loggable_actions": sorted(logging.NON_LOGGABLE_ACTIONS),
        "checkpoint.dir": "/".join(checkpoint.CHECKPOINT_DIR_PARTS),
        "checkpoint.file_prefix": checkpoint.CHECKPOINT_FILE_PREFIX,
        "db.default_page_size": db.DEFAULT_PAGE_SIZE,
        "db.id_column": db.ID_COLUMN,
        "db.api_host_default_execution_mode": db.API_HOST_DEFAULT_EXECUTION_MODE.value,
    }


def test_python_constants_equal_the_wire_spec():
    spec = flatten(yaml.safe_load(SPEC.read_text()))
    ours = python_values()
    assert sorted(set(spec) - set(ours)) == [], "keys of spec/wire.yaml no Python constant is checked against"
    assert sorted(set(ours) - set(spec)) == [], "checked here but missing from spec/wire.yaml"
    mismatched = {key: (ours[key], spec[key]) for key in spec if ours[key] != spec[key]}
    assert mismatched == {}, "(python, spec)"
