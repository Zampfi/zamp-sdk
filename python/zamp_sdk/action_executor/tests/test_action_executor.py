import json
import math
import uuid
from datetime import timedelta
from unittest.mock import AsyncMock, MagicMock, patch

import pytest

from conftest import drained_steps
from zamp_sdk.action_executor import action_executor as _action_executor_module
from zamp_sdk.action_executor.action_executor import ActionExecutor
from zamp_sdk.action_executor.constants.inline import (
    INLINE_RESPONSE_GRACE_SECONDS,
    INLINE_SERVER_DEFAULT_TIMEOUT_SECONDS,
)
from zamp_sdk.action_executor.constants.polling import (
    POST_RETRY_BACKOFF_COEFFICIENT,
    POST_RETRY_INITIAL_INTERVAL_SECONDS,
    POST_RETRY_MAX_INTERVAL_SECONDS,
)
from zamp_sdk.action_executor.execution_mode import ExecutionMode
from zamp_sdk.action_executor.models import ActionRequest, RetryPolicy, SdkConfig
from zamp_sdk.action_executor.utils import HttpClientError
from zamp_sdk.capture import drain_log_capture, start_log_capture
from zamp_sdk.version import __version__

_MODULE = "zamp_sdk.action_executor.action_executor"

# The API path is the default, so reaching it needs no host declaration.
_API_ENV: dict[str, str] = {}
_HUB_ENV = {"ZAMP_SDK_EXECUTION_HOST": "actions_hub"}


def _http_error(status_code: int) -> HttpClientError:
    return HttpClientError(f"HTTP {status_code}", status_code=status_code, response_body="boom")


class TestExecute:
    """Tests for the public ActionExecutor.execute() entry point (sandbox path)."""

    async def test_explicit_config_forwarded(self, base_url, auth_token):
        with (
            patch.dict("os.environ", _API_ENV, clear=False),
            patch.object(ActionExecutor, "_execute_action", new_callable=AsyncMock) as mock,
        ):
            mock.return_value = {"result": "ok"}

            result = await ActionExecutor.execute(
                "send_invoice",
                {"id": "inv_1"},
                base_url=base_url,
                auth_token=auth_token,
            )

            assert result == {"result": "ok"}
            call_kwargs = mock.call_args.kwargs
            config = call_kwargs["config"]
            assert isinstance(config, SdkConfig)
            assert config.base_url == base_url
            assert config.auth_token == auth_token

    async def test_falls_back_to_env_vars(self, base_url, auth_token):
        env = {"ZAMP_BASE_URL": base_url, "ZAMP_AUTH_TOKEN": auth_token, **_API_ENV}
        with (
            patch.object(ActionExecutor, "_execute_action", new_callable=AsyncMock) as mock,
            patch.dict("os.environ", env, clear=False),
        ):
            mock.return_value = "done"
            result = await ActionExecutor.execute("my_action", {"k": "v"})

            assert result == "done"
            mock.assert_awaited_once()
            config = mock.call_args.kwargs["config"]
            assert config.base_url == base_url
            assert config.auth_token == auth_token

    async def test_raises_when_env_vars_missing(self):
        with (
            patch.dict("os.environ", _API_ENV, clear=True),
            pytest.raises(KeyError, match="ZAMP_BASE_URL"),
        ):
            await ActionExecutor.execute("action", {})

    async def test_forwards_all_params(self, base_url, auth_token):
        retry = RetryPolicy.default()
        timeout = timedelta(minutes=5)

        with (
            patch.dict("os.environ", _API_ENV, clear=False),
            patch.object(ActionExecutor, "_execute_action", new_callable=AsyncMock) as mock,
        ):
            mock.return_value = None

            await ActionExecutor.execute(
                "action",
                {"x": 1},
                base_url=base_url,
                auth_token=auth_token,
                summary="test summary",
                return_type=dict,
                action_retry_policy=retry,
                action_start_to_close_timeout=timeout,
            )

            call_kwargs = mock.call_args.kwargs
            assert call_kwargs["summary"] == "test summary"
            assert call_kwargs["return_type"] is dict
            assert call_kwargs["action_retry_policy"] is retry
            assert call_kwargs["action_start_to_close_timeout"] == timeout

    async def test_returns_result(self, base_url, auth_token):
        with (
            patch.dict("os.environ", _API_ENV, clear=False),
            patch.object(ActionExecutor, "_execute_action", new_callable=AsyncMock) as mock,
        ):
            mock.return_value = {"amount": 42}

            result = await ActionExecutor.execute(
                "calc",
                {},
                base_url=base_url,
                auth_token=auth_token,
            )

            assert result == {"amount": 42}


class TestExecuteDispatch:
    """Tests for the api-vs-actions-hub dispatch in ActionExecutor.execute().

    The API path is the default so an SDK used outside Zamp's own runtimes works with no
    configuration; a host providing an ActionsHub opts in via ZAMP_SDK_EXECUTION_HOST.
    """

    async def test_unconfigured_env_takes_http_path(self, base_url, auth_token):
        with (
            patch.dict("os.environ", {}, clear=True),
            patch.object(ActionExecutor, "_execute_via_api", new_callable=AsyncMock) as api_mock,
            patch.object(ActionExecutor, "_execute_via_actions_hub", new_callable=AsyncMock) as ah_mock,
        ):
            api_mock.return_value = "api-result"

            result = await ActionExecutor.execute(
                "action",
                {},
                base_url=base_url,
                auth_token=auth_token,
                execution_mode=ExecutionMode.SYNC,
            )

            assert result == "api-result"
            api_mock.assert_awaited_once()
            ah_mock.assert_not_called()
            request = api_mock.call_args.args[0]
            assert request.base_url == base_url
            assert request.auth_token == auth_token

    async def test_declared_hub_uses_actions_hub_path(self, base_url, auth_token):
        with (
            patch.dict("os.environ", _HUB_ENV, clear=True),
            patch("zamp_sdk.action_executor.routing.get_action_gateway", return_value=None),
            patch.object(ActionExecutor, "_execute_via_api", new_callable=AsyncMock) as api_mock,
            patch.object(ActionExecutor, "_execute_via_actions_hub", new_callable=AsyncMock) as ah_mock,
        ):
            ah_mock.return_value = "hub-result"

            result = await ActionExecutor.execute(
                "action",
                {"p": 1},
                execution_mode=ExecutionMode.ASYNC,
            )

            assert result == "hub-result"
            ah_mock.assert_awaited_once()
            api_mock.assert_not_called()
            assert ah_mock.call_args.args[0].execution_mode is ExecutionMode.ASYNC

    async def test_a_stray_legacy_inside_sandbox_var_changes_nothing(self):
        """The SDK no longer reads INSIDE_SANDBOX anywhere. A runtime that still injects it
        (the sandbox image does) must reach the API path by being unconfigured, exactly like
        any other caller — not by that variable being honoured."""
        with (
            patch.dict("os.environ", {"INSIDE_SANDBOX": "true"}, clear=True),
            patch("zamp_sdk.action_executor.routing.get_action_gateway", return_value=None),
            patch.object(ActionExecutor, "_execute_via_api", new_callable=AsyncMock) as api_mock,
            patch.object(ActionExecutor, "_execute_via_actions_hub", new_callable=AsyncMock) as ah_mock,
        ):
            api_mock.return_value = "api"

            await ActionExecutor.execute("action", {})

            api_mock.assert_awaited_once()
            ah_mock.assert_not_called()

    @pytest.mark.parametrize("value", ["", "   ", "api", "API", " Api "])
    async def test_api_and_blank_values_take_the_http_path(self, value):
        with (
            patch.dict("os.environ", {"ZAMP_SDK_EXECUTION_HOST": value}, clear=True),
            patch.object(ActionExecutor, "_execute_via_api", new_callable=AsyncMock) as api_mock,
            patch.object(ActionExecutor, "_execute_via_actions_hub", new_callable=AsyncMock) as ah_mock,
        ):
            api_mock.return_value = "api"

            await ActionExecutor.execute("action", {})

            api_mock.assert_awaited_once()
            ah_mock.assert_not_called()

    @pytest.mark.parametrize("value", ["ACTIONS_HUB", " actions_hub "])
    async def test_the_host_value_is_case_and_space_insensitive(self, value):
        with (
            patch.dict("os.environ", {"ZAMP_SDK_EXECUTION_HOST": value}, clear=True),
            patch("zamp_sdk.action_executor.routing.get_action_gateway", return_value=None),
            patch.object(ActionExecutor, "_execute_via_actions_hub", new_callable=AsyncMock) as ah_mock,
        ):
            ah_mock.return_value = "hub"

            await ActionExecutor.execute("action", {})

            ah_mock.assert_awaited_once()

    async def test_an_unknown_host_raises_rather_than_falling_back(self):
        """A typo must not silently change transport: falling back to the API would send
        an action over HTTP from a process that meant to dispatch it in-process."""
        with patch.dict("os.environ", {"ZAMP_SDK_EXECUTION_HOST": "actionshub"}, clear=True):
            with pytest.raises(ValueError, match="not a known execution host"):
                await ActionExecutor.execute("action", {})


class TestExecuteViaActionsHub:
    """Tests for the private ActionExecutor._execute_via_actions_hub() method."""

    @pytest.mark.parametrize("mode", [ExecutionMode.SYNC, ExecutionMode.DURABLE])
    async def test_delegates_to_actions_hub_with_mapped_mode(self, mode):
        fake_ah = MagicMock()
        fake_ah.execute_action = AsyncMock(return_value="ok")

        fake_ah_mode = MagicMock(name="AHExecutionMode")
        fake_ah_mode.TEMPORAL_SYNC = "TEMPORAL_SYNC_SENTINEL"

        constructed: dict = {}

        class FakeAHRetry:
            def __init__(self, **kwargs):
                constructed.update(kwargs)

        with (
            patch.dict(
                "sys.modules",
                {
                    "zamp_public_workflow_sdk": MagicMock(),
                    "zamp_public_workflow_sdk.actions_hub": MagicMock(ActionsHub=fake_ah),
                    "zamp_public_workflow_sdk.actions_hub.constants": MagicMock(
                        ExecutionMode=fake_ah_mode,
                    ),
                    "zamp_public_workflow_sdk.actions_hub.models": MagicMock(),
                    "zamp_public_workflow_sdk.actions_hub.models.core_models": MagicMock(
                        RetryPolicy=FakeAHRetry,
                    ),
                },
            ),
        ):
            result = await ActionExecutor._execute_via_actions_hub(
                ActionRequest(
                    action_name="send",
                    params={"x": 1},
                    summary="s",
                    execution_mode=mode,
                    action_start_to_close_timeout=timedelta(seconds=30),
                )
            )

            assert result == "ok"
            fake_ah.execute_action.assert_awaited_once()
            kwargs = fake_ah.execute_action.call_args.kwargs
            assert kwargs["execution_mode"] == "TEMPORAL_SYNC_SENTINEL"
            assert "inject_zamp_metadata_context" not in kwargs
            assert "return_type" not in kwargs
            # When the caller passes no policy, the SDK's own default flows through
            # instead of None — guarantees we don't inherit ActionsHub's longer default.
            assert isinstance(kwargs["action_retry_policy"], FakeAHRetry)
            sdk_default = RetryPolicy.default()
            assert constructed["maximum_attempts"] == sdk_default.maximum_attempts
            assert kwargs["action_start_to_close_timeout"] == timedelta(seconds=30)
            # Action name and params are passed positionally.
            args = fake_ah.execute_action.call_args.args
            assert args == ("send", {"x": 1})

    async def test_converts_retry_policy_to_ah_retry_policy(self):
        fake_ah = MagicMock()
        fake_ah.execute_action = AsyncMock(return_value=None)

        fake_ah_mode = MagicMock()
        fake_ah_mode.INLINE = "INLINE_SENTINEL"

        constructed: dict = {}

        class FakeAHRetry:
            def __init__(self, **kwargs):
                constructed.update(kwargs)

        with patch.dict(
            "sys.modules",
            {
                "zamp_public_workflow_sdk": MagicMock(),
                "zamp_public_workflow_sdk.actions_hub": MagicMock(ActionsHub=fake_ah),
                "zamp_public_workflow_sdk.actions_hub.constants": MagicMock(
                    ExecutionMode=fake_ah_mode,
                ),
                "zamp_public_workflow_sdk.actions_hub.models": MagicMock(),
                "zamp_public_workflow_sdk.actions_hub.models.core_models": MagicMock(
                    RetryPolicy=FakeAHRetry,
                ),
            },
        ):
            retry = RetryPolicy.default()
            await ActionExecutor._execute_via_actions_hub(
                ActionRequest(
                    action_name="a",
                    params={},
                    execution_mode=ExecutionMode.INLINE,
                    action_retry_policy=retry,
                )
            )

        assert constructed["maximum_attempts"] == retry.maximum_attempts
        assert constructed["initial_interval"] == retry.initial_interval
        assert constructed["maximum_interval"] == retry.maximum_interval
        assert constructed["backoff_coefficient"] == retry.backoff_coefficient
        forwarded = fake_ah.execute_action.call_args.kwargs["action_retry_policy"]
        assert isinstance(forwarded, FakeAHRetry)


class TestExecuteAction:
    """Tests for the private ActionExecutor._execute_action() method."""

    def _executor(self) -> ActionExecutor:
        return ActionExecutor()

    def _make_config(
        self,
        base_url: str = "https://api.zamp.test",
        auth_token: str = "tok",
    ) -> SdkConfig:
        return SdkConfig(base_url=base_url, auth_token=auth_token)

    async def test_builds_correct_post_body(self):
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": {"ok": True}}

        with patch(f"{_MODULE}.HttpClient", return_value=mock_client):
            await self._executor()._execute_action(
                action_name="send_email",
                params={"to": "a@b.com"},
                config=self._make_config(),
            )

            body = mock_client.post.call_args.kwargs["data"]
            assert body["action_name"] == "send_email"
            assert body["params"] == {"to": "a@b.com"}
            assert body["is_external_action"] is True

    async def test_sends_branch_headers_when_in_a_branch(self, monkeypatch):
        monkeypatch.setenv("ZAMP_BASE_URL", "https://api.zamp.test")
        monkeypatch.setenv("ZAMP_AUTH_TOKEN", "tok")
        monkeypatch.setenv("ZAMP_BRANCH_ID", "feature-x")
        monkeypatch.setenv("ZAMP_DB_BRANCH_MODE", "test")
        monkeypatch.setenv("ZAMP_ENVIRONMENT", "test")
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}
        with patch(f"{_MODULE}.HttpClient", return_value=mock_client) as client_cls:
            await self._executor()._execute_action(action_name="a", params={}, config=self._make_config())
        headers = client_cls.call_args.kwargs["default_headers"]
        assert headers["X-BRANCH-ID"] == "feature-x"
        assert headers["X-DB-BRANCH-MODE"] == "test"
        assert headers["X-ENVIRONMENT"] == "test"
        assert headers["Authorization"] == "Bearer tok"

    async def test_branch_headers_not_sent_to_another_deployment(self, monkeypatch):
        # The branch belongs to the ambient deployment; a call pointed elsewhere must
        # not carry it there.
        monkeypatch.setenv("ZAMP_BASE_URL", "https://ambient.zamp.test")
        monkeypatch.setenv("ZAMP_AUTH_TOKEN", "ambient-tok")
        monkeypatch.setenv("ZAMP_BRANCH_ID", "feature-x")
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}
        with patch(f"{_MODULE}.HttpClient", return_value=mock_client) as client_cls:
            await self._executor()._execute_action(action_name="a", params={}, config=self._make_config())
        assert client_cls.call_args.kwargs["default_headers"] == {"Authorization": "Bearer tok"}

    async def test_branch_headers_sent_with_another_token_on_same_deployment(self, monkeypatch):
        monkeypatch.setenv("ZAMP_BASE_URL", "https://api.zamp.test")
        monkeypatch.setenv("ZAMP_AUTH_TOKEN", "ambient-tok")
        monkeypatch.setenv("ZAMP_BRANCH_ID", "feature-x")
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}
        with patch(f"{_MODULE}.HttpClient", return_value=mock_client) as client_cls:
            await self._executor()._execute_action(action_name="a", params={}, config=self._make_config())
        assert client_cls.call_args.kwargs["default_headers"]["X-BRANCH-ID"] == "feature-x"

    async def test_sends_no_branch_headers_outside_a_branch(self, monkeypatch):
        monkeypatch.delenv("ZAMP_BRANCH_ID", raising=False)
        monkeypatch.delenv("ZAMP_DB_BRANCH_MODE", raising=False)
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}
        with patch(f"{_MODULE}.HttpClient", return_value=mock_client) as client_cls:
            await self._executor()._execute_action(action_name="a", params={}, config=self._make_config())
        assert client_cls.call_args.kwargs["default_headers"] == {"Authorization": "Bearer tok"}

    async def test_sends_eval_trial_header_in_an_eval_trial(self, monkeypatch):
        monkeypatch.setenv("ZAMP_BASE_URL", "https://api.zamp.test")
        monkeypatch.setenv("ZAMP_AUTH_TOKEN", "tok")
        monkeypatch.delenv("ZAMP_BRANCH_ID", raising=False)
        monkeypatch.setenv("ZAMP_EVAL_TRIAL_ID", "run1-1-item1-1")
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}

        with patch(f"{_MODULE}.HttpClient", return_value=mock_client) as client_cls:
            await self._executor()._execute_action(action_name="a", params={}, config=self._make_config())

        assert client_cls.call_args.kwargs["default_headers"] == {
            "Authorization": "Bearer tok",
            "X-EVAL-TRIAL-ID": "run1-1-item1-1",
        }

    async def test_sends_mock_case_header_in_a_mock_case(self, monkeypatch):
        monkeypatch.setenv("ZAMP_BASE_URL", "https://api.zamp.test")
        monkeypatch.setenv("ZAMP_AUTH_TOKEN", "tok")
        monkeypatch.delenv("ZAMP_BRANCH_ID", raising=False)
        monkeypatch.setenv("ZAMP_EVAL_TRIAL_ID", "run1-1-item1-1")
        monkeypatch.setenv("ZAMP_MOCK_CASE_ID", "case-1")
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}

        with patch(f"{_MODULE}.HttpClient", return_value=mock_client) as client_cls:
            await self._executor()._execute_action(action_name="a", params={}, config=self._make_config())

        assert client_cls.call_args.kwargs["default_headers"] == {
            "Authorization": "Bearer tok",
            "X-EVAL-TRIAL-ID": "run1-1-item1-1",
            "X-MOCK-CASE-ID": "case-1",
        }

    async def test_mock_case_header_not_sent_to_another_deployment(self, monkeypatch):
        monkeypatch.setenv("ZAMP_BASE_URL", "https://ambient.zamp.test")
        monkeypatch.setenv("ZAMP_MOCK_CASE_ID", "case-1")
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}

        with patch(f"{_MODULE}.HttpClient", return_value=mock_client) as client_cls:
            await self._executor()._execute_action(action_name="a", params={}, config=self._make_config())

        assert "X-MOCK-CASE-ID" not in client_cls.call_args.kwargs["default_headers"]

    async def test_eval_trial_header_not_sent_to_another_deployment(self, monkeypatch):
        monkeypatch.setenv("ZAMP_BASE_URL", "https://ambient.zamp.test")
        monkeypatch.setenv("ZAMP_EVAL_TRIAL_ID", "run1-1-item1-1")
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}

        with (
            patch(f"{_MODULE}.HttpClient", return_value=mock_client) as client_cls,
            patch(f"{_MODULE}.current_eval_trial_id") as eval_trial_id,
        ):
            await self._executor()._execute_action(action_name="a", params={}, config=self._make_config())

        assert "X-EVAL-TRIAL-ID" not in client_cls.call_args.kwargs["default_headers"]
        eval_trial_id.assert_not_called()

    async def test_includes_channel_context_in_body_when_provided(self):
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}
        cc = {
            "channel_type": "conversation",
            "channel_id": str(uuid.uuid4()),
            "streaming_id": "s",
            "message_id": "m",
            "tool_call_id": "t",
            "run_id": "r",
        }
        with patch(f"{_MODULE}.HttpClient", return_value=mock_client):
            await self._executor()._execute_action(
                action_name="a",
                params={"p": 1},
                config=self._make_config(),
                channel_context=cc,
            )
        assert mock_client.post.call_args.kwargs["data"]["channel_context"] == cc

    async def test_omits_channel_context_from_body_when_none(self):
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}
        with patch(f"{_MODULE}.HttpClient", return_value=mock_client):
            await self._executor()._execute_action(
                action_name="a",
                params={"p": 1},
                config=self._make_config(),
            )
        assert "channel_context" not in mock_client.post.call_args.kwargs["data"]

    @pytest.mark.parametrize(
        ("env", "expected"),
        [
            ({"ZAMP_RERUN_CHAIN_ID": "chain-1", "ZAMP_TOOL_CALL_ID": "call-2"}, "chain-1"),
            ({"ZAMP_TOOL_CALL_ID": "call-2"}, "call-2"),
            ({"ZAMP_RERUN_CHAIN_ID": "chain-1"}, "chain-1"),
            ({}, None),
        ],
    )
    async def test_rerun_chain_id_in_body(self, monkeypatch, env, expected):
        monkeypatch.delenv("ZAMP_RERUN_CHAIN_ID", raising=False)
        monkeypatch.delenv("ZAMP_TOOL_CALL_ID", raising=False)
        for key, value in env.items():
            monkeypatch.setenv(key, value)
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-123"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}
        with patch(f"{_MODULE}.HttpClient", return_value=mock_client):
            await self._executor()._execute_action(action_name="a", params={}, config=self._make_config())
        body = mock_client.post.call_args.kwargs["data"]
        if expected is None:
            assert "rerun_chain_id" not in body
        else:
            assert body["rerun_chain_id"] == expected

    async def test_sends_sdk_default_retry_policy_when_none_passed(self):
        # When the caller does not supply a retry policy, the SDK must inject its
        # own (short) default so the server doesn't apply its longer fallback.
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-default"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}

        with patch(f"{_MODULE}.HttpClient", return_value=mock_client):
            await self._executor()._execute_action(
                action_name="fallback",
                params={},
                config=self._make_config(),
            )

            body = mock_client.post.call_args.kwargs["data"]
            sdk_default = RetryPolicy.default()
            assert body["retry_policy"]["maximum_attempts"] == sdk_default.maximum_attempts

    async def test_includes_optional_fields(self):
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-456"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}

        retry = RetryPolicy(
            initial_interval=timedelta(seconds=1),
            maximum_attempts=7,
            maximum_interval=timedelta(minutes=2),
            backoff_coefficient=2.0,
        )

        with patch(f"{_MODULE}.HttpClient", return_value=mock_client):
            await self._executor()._execute_action(
                action_name="process",
                params={},
                config=self._make_config(),
                summary="Test summary",
                action_retry_policy=retry,
                action_start_to_close_timeout=timedelta(minutes=10),
            )

            body = mock_client.post.call_args.kwargs["data"]
            assert body["summary"] == "Test summary"
            # Caller-supplied policy is forwarded verbatim, not overridden by the SDK default.
            assert body["retry_policy"]["maximum_attempts"] == 7
            assert body["start_to_close_timeout_seconds"] == 600.0

    async def test_polls_after_post(self):
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-789"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": {"val": 1}}

        with patch(f"{_MODULE}.HttpClient", return_value=mock_client):
            result = await self._executor()._execute_action(
                action_name="calc",
                params={},
                config=self._make_config(),
            )

            mock_client.get.assert_awaited()
            assert result == {"val": 1}

    async def test_poll_timeout_extends_with_start_to_close(self):
        # A start-to-close timeout above the default extends the client poll
        # timeout so a long-running action is not abandoned at the default.
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-long"}

        with (
            patch(f"{_MODULE}.HttpClient", return_value=mock_client),
            patch.object(ActionExecutor, "_poll_action_result", new_callable=AsyncMock) as mock_poll,
        ):
            mock_poll.return_value = {"ok": True}
            await self._executor()._execute_action(
                action_name="extract",
                params={},
                config=self._make_config(),
                action_start_to_close_timeout=timedelta(hours=2),
            )

            assert mock_poll.await_args.kwargs["poll_timeout"] == 7200.0

    async def test_poll_timeout_defaults_to_one_hour_when_no_start_to_close(self):
        # With no explicit budget the client polls for the 3600s default ceiling.
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-def"}

        with (
            patch(f"{_MODULE}.HttpClient", return_value=mock_client),
            patch.object(ActionExecutor, "_poll_action_result", new_callable=AsyncMock) as mock_poll,
        ):
            mock_poll.return_value = None
            await self._executor()._execute_action(
                action_name="x",
                params={},
                config=self._make_config(),
            )

            assert mock_poll.await_args.kwargs["poll_timeout"] == 3600.0

    async def test_poll_timeout_not_reduced_below_default(self):
        # A short start-to-close timeout must NOT shrink the poll below the default.
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-short"}

        with (
            patch(f"{_MODULE}.HttpClient", return_value=mock_client),
            patch(f"{_MODULE}.POLL_TIMEOUT_SECONDS", 600.0),
            patch.object(ActionExecutor, "_poll_action_result", new_callable=AsyncMock) as mock_poll,
        ):
            mock_poll.return_value = None
            await self._executor()._execute_action(
                action_name="y",
                params={},
                config=self._make_config(),
                action_start_to_close_timeout=timedelta(seconds=30),
            )

            assert mock_poll.await_args.kwargs["poll_timeout"] == 600.0

    async def test_uses_return_type_model_validate(self):
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-abc"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": {"x": 1}}

        mock_model = MagicMock()
        mock_model.model_validate.return_value = "validated"

        with patch(f"{_MODULE}.HttpClient", return_value=mock_client):
            result = await self._executor()._execute_action(
                action_name="typed",
                params={},
                config=self._make_config(),
                return_type=mock_model,
            )

            mock_model.model_validate.assert_called_once_with({"x": 1})
            assert result == "validated"

    async def test_constructs_client_with_auth_header(self):
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-xyz"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}

        with patch(f"{_MODULE}.HttpClient", return_value=mock_client) as mock_cls:
            await self._executor()._execute_action(
                action_name="test",
                params={},
                config=self._make_config(
                    base_url="https://api.zamp.test",
                    auth_token="my-token",
                ),
            )

            mock_cls.assert_called_once_with(
                base_url="https://api.zamp.test",
                default_headers={"Authorization": "Bearer my-token"},
            )


class TestPostAction:
    """Tests for the private ActionExecutor._post_action() method."""

    def _executor(self) -> ActionExecutor:
        return ActionExecutor()

    async def test_returns_response_on_first_success(self):
        client = AsyncMock()
        client.post.return_value = {"id": "action-1"}

        result = await self._executor()._post_action(client, "/actions", {"a": 1})

        assert result == {"id": "action-1"}
        assert client.post.await_count == 1

    async def test_retries_on_5xx_then_succeeds(self):
        client = AsyncMock()
        client.post.side_effect = [_http_error(500), _http_error(503), {"id": "action-ok"}]

        with patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock) as mock_sleep:
            result = await self._executor()._post_action(client, "/actions", {})

        assert result == {"id": "action-ok"}
        assert client.post.await_count == 3
        # Backoff grows between retries: first wait is the initial interval, then ×coeff.
        waits = [c.args[0] for c in mock_sleep.await_args_list]
        assert waits == [
            POST_RETRY_INITIAL_INTERVAL_SECONDS,
            POST_RETRY_INITIAL_INTERVAL_SECONDS * POST_RETRY_BACKOFF_COEFFICIENT,
        ]

    async def test_does_not_retry_on_4xx(self):
        client = AsyncMock()
        client.post.side_effect = _http_error(404)

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
            pytest.raises(HttpClientError, match="HTTP 404"),
        ):
            await self._executor()._post_action(client, "/actions", {})

        assert client.post.await_count == 1

    async def test_raises_when_retry_timeout_budget_exhausted(self):
        # Bounded by a time budget (like the poll loop), not an attempt count.
        # sleep is patched, so elapsed advances by the backoff intervals. With a
        # budget of 2× the initial interval, the 3rd 5xx finds elapsed
        # (initial + initial×coeff) past the budget and re-raises → 3 POSTs.
        client = AsyncMock()
        client.post.side_effect = _http_error(500)

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
            pytest.raises(HttpClientError, match="HTTP 500"),
        ):
            await self._executor()._post_action(
                client, "/actions", {}, retry_timeout=POST_RETRY_INITIAL_INTERVAL_SECONDS * 2
            )

        assert client.post.await_count == 3

    async def test_backoff_is_capped_at_max_interval(self):
        client = AsyncMock()
        client.post.side_effect = _http_error(502)

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock) as mock_sleep,
            pytest.raises(HttpClientError),
        ):
            await self._executor()._post_action(client, "/actions", {}, retry_timeout=90.0)

        waits = [c.args[0] for c in mock_sleep.await_args_list]
        # Starts at the initial interval, multiplies by the coefficient each step,
        # and is capped at the max interval (which it then holds).
        assert waits[0] == POST_RETRY_INITIAL_INTERVAL_SECONDS
        for prev, nxt in zip(waits, waits[1:]):
            assert nxt == min(prev * POST_RETRY_BACKOFF_COEFFICIENT, POST_RETRY_MAX_INTERVAL_SECONDS)
        assert waits[-1] == POST_RETRY_MAX_INTERVAL_SECONDS

    async def test_execute_action_retries_post_on_5xx(self):
        # End-to-end through _execute_action: a transient 5xx on create is retried.
        mock_client = AsyncMock()
        mock_client.post.side_effect = [_http_error(500), {"id": "action-retry"}]
        mock_client.get.return_value = {"status": "COMPLETED", "result": {"ok": True}}

        with (
            patch(f"{_MODULE}.HttpClient", return_value=mock_client),
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
        ):
            result = await self._executor()._execute_action(
                action_name="retryable",
                params={},
                config=SdkConfig(base_url="https://api.zamp.test", auth_token="tok"),
            )

        assert result == {"ok": True}
        assert mock_client.post.await_count == 2


class TestInlineExecution:
    """ExecutionMode.INLINE on the API route: one POST, result read off the response."""

    def _config(self) -> SdkConfig:
        return SdkConfig(base_url="https://api.zamp.test", auth_token="tok")

    async def _run(self, client, mode, **kwargs):
        with (
            patch(f"{_MODULE}.HttpClient", return_value=client),
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
        ):
            return await ActionExecutor._execute_action(
                action_name="a", params={}, config=self._config(), execution_mode=mode, **kwargs
            )

    async def test_completed_returns_result_without_polling(self):
        client = AsyncMock()
        client.post.return_value = {"id": "i1", "status": "COMPLETED", "result": {"v": 1}}

        result = await self._run(client, ExecutionMode.INLINE)

        assert result == {"v": 1}
        assert client.post.await_count == 1
        client.get.assert_not_called()

    async def test_without_a_timeout_waits_for_the_platform_default_plus_grace(self):
        """The platform answers (TIMED_OUT included) before the client gives up."""
        client = AsyncMock()
        client.post.return_value = {"id": "i1", "status": "COMPLETED", "result": None}

        await self._run(client, ExecutionMode.INLINE)

        body = client.post.call_args.kwargs["data"]
        assert body["execution_mode"] == "INLINE"
        assert "start_to_close_timeout_seconds" not in body
        expected = math.ceil(INLINE_SERVER_DEFAULT_TIMEOUT_SECONDS + INLINE_RESPONSE_GRACE_SECONDS)
        assert client.post.call_args.kwargs["timeout"] == expected

    async def test_caller_timeout_is_sent_and_waited_for_plus_grace(self):
        client = AsyncMock()
        client.post.return_value = {"id": "i1", "status": "COMPLETED", "result": None}

        await self._run(client, ExecutionMode.INLINE, action_start_to_close_timeout=timedelta(seconds=5.5))

        assert client.post.call_args.kwargs["data"]["start_to_close_timeout_seconds"] == 5.5
        assert client.post.call_args.kwargs["timeout"] == math.ceil(5.5 + INLINE_RESPONSE_GRACE_SECONDS)

    @pytest.mark.parametrize("status", ["FAILED", "TIMED_OUT"])
    async def test_terminal_failure_raises(self, status):
        client = AsyncMock()
        client.post.return_value = {"id": "i1", "status": status, "error": "nope"}

        with pytest.raises(RuntimeError, match=f"i1 {status}: nope"):
            await self._run(client, ExecutionMode.INLINE)

        client.get.assert_not_called()

    async def test_running_response_raises_without_polling(self):
        client = AsyncMock()
        client.post.return_value = {"id": "i1", "status": "RUNNING"}

        with pytest.raises(RuntimeError, match="i1 unexpected status: RUNNING"):
            await self._run(client, ExecutionMode.INLINE)

        client.get.assert_not_called()

    async def test_not_opted_in_422_propagates_without_retry_or_poll(self):
        client = AsyncMock()
        client.post.side_effect = _http_error(422)

        with pytest.raises(HttpClientError) as exc_info:
            await self._run(client, ExecutionMode.INLINE)

        assert exc_info.value.status_code == 422
        assert client.post.await_count == 1
        client.get.assert_not_called()

    async def test_5xx_is_not_retried(self):
        client = AsyncMock()
        client.post.side_effect = _http_error(503)

        with pytest.raises(HttpClientError):
            await self._run(client, ExecutionMode.INLINE)

        assert client.post.await_count == 1

    async def test_return_type_validates_inline_result(self):
        class Model:
            @staticmethod
            def model_validate(value):
                return ("validated", value)

        client = AsyncMock()
        client.post.return_value = {"id": "i1", "status": "COMPLETED", "result": 3}

        assert await self._run(client, ExecutionMode.INLINE, return_type=Model) == ("validated", 3)

    @pytest.mark.parametrize("mode", [None, ExecutionMode.ASYNC, ExecutionMode.SYNC, ExecutionMode.DURABLE])
    async def test_other_modes_send_no_mode_and_poll(self, mode):
        client = AsyncMock()
        client.post.return_value = {"id": "i1"}
        client.get.return_value = {"status": "COMPLETED", "result": 1}

        await self._run(client, mode)

        body = client.post.call_args.kwargs["data"]
        assert "execution_mode" not in body
        assert "start_to_close_timeout_seconds" not in body
        assert "timeout" not in client.post.call_args.kwargs
        client.get.assert_awaited()

    async def test_execute_via_api_passes_mode_through(self):
        request = ActionRequest(action_name="a", params={}, execution_mode=ExecutionMode.INLINE)
        with (
            patch.dict("os.environ", {"ZAMP_BASE_URL": "https://x", "ZAMP_AUTH_TOKEN": "t"}),
            patch.object(ActionExecutor, "_execute_action", new_callable=AsyncMock) as mock_exec,
        ):
            await ActionExecutor._execute_via_api(request)

        assert mock_exec.call_args.kwargs["execution_mode"] is ExecutionMode.INLINE

    async def test_gateway_ignores_inline(self):
        gateway = AsyncMock(return_value="g")
        request = ActionRequest(action_name="a", params={"p": 1}, execution_mode=ExecutionMode.INLINE)

        assert await ActionExecutor._execute_via_gateway(request, gateway) == "g"

        assert gateway.call_args.args == ("a", {"p": 1})
        assert set(gateway.call_args.kwargs) == {
            "summary",
            "return_type",
            "action_retry_policy",
            "action_start_to_close_timeout",
        }


class TestExecuteRejectsBadArguments:
    """``execute`` validates its arguments before choosing a route, so nothing is sent."""

    @pytest.mark.parametrize(
        "kwargs",
        [
            {"action_start_to_close_timeout": timedelta(0)},
            {"execution_mode": "inline"},
        ],
    )
    async def test_rejected_before_routing(self, kwargs):
        with patch(f"{_MODULE}.resolve_route", new_callable=AsyncMock) as route:
            with pytest.raises(ValueError):
                await ActionExecutor.execute("a", {}, **kwargs)

        route.assert_not_awaited()


class TestResultOrRaise:
    def test_completed_returns_result(self):
        assert ActionExecutor._result_or_raise({"status": "COMPLETED", "result": {"a": 1}}, "x") == {"a": 1}

    @pytest.mark.parametrize("status", ["FAILED", "TIMED_OUT", "CANCELED"])
    def test_terminal_failure_raises_with_error(self, status):
        with pytest.raises(RuntimeError, match=f"Action x {status}: bad"):
            ActionExecutor._result_or_raise({"status": status, "error": "bad"}, "x")

    def test_missing_error_says_unknown(self):
        with pytest.raises(RuntimeError, match="unknown error"):
            ActionExecutor._result_or_raise({"status": "FAILED"}, "x")

    def test_null_error_says_no_reason_given(self):
        with pytest.raises(RuntimeError, match="^Action x TIMED_OUT: no reason given$"):
            ActionExecutor._result_or_raise({"status": "TIMED_OUT", "error": None}, "x")

    def test_unexpected_status_raises(self):
        with pytest.raises(RuntimeError, match="unexpected status: WEIRD"):
            ActionExecutor._result_or_raise({"status": "WEIRD"}, "x")


class TestPollActionResult:
    """Tests for the private ActionExecutor._poll_action_result() method."""

    def _executor(self) -> ActionExecutor:
        return ActionExecutor()

    async def test_returns_result_on_completed(self):
        client = AsyncMock()
        client.get.return_value = {"status": "COMPLETED", "result": {"data": 42}}

        with patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock):
            result = await self._executor()._poll_action_result(client, "action-1")

        assert result == {"data": 42}

    async def test_raises_on_failed(self):
        client = AsyncMock()
        client.get.return_value = {"status": "FAILED", "error": "boom"}

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
            pytest.raises(RuntimeError, match="FAILED.*boom"),
        ):
            await self._executor()._poll_action_result(client, "action-2")

    async def test_raises_on_canceled(self):
        client = AsyncMock()
        client.get.return_value = {"status": "CANCELED", "error": "cancelled"}

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
            pytest.raises(RuntimeError, match="CANCELED"),
        ):
            await self._executor()._poll_action_result(client, "action-3")

    async def test_raises_on_timed_out(self):
        client = AsyncMock()
        client.get.return_value = {"status": "TIMED_OUT", "error": "timeout"}

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
            pytest.raises(RuntimeError, match="TIMED_OUT"),
        ):
            await self._executor()._poll_action_result(client, "action-4")

    async def test_null_error_says_no_reason_given(self):
        client = AsyncMock()
        client.get.return_value = {"status": "TERMINATED", "error": None}

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
            pytest.raises(RuntimeError, match="^Action action-5 TERMINATED: no reason given$"),
        ):
            await self._executor()._poll_action_result(client, "action-5")

    async def test_raises_timeout_error_when_poll_exceeds_limit(self):
        client = AsyncMock()
        client.get.return_value = {"status": "RUNNING"}

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
            patch(f"{_MODULE}.POLL_TIMEOUT_SECONDS", 2.0),
            patch(f"{_MODULE}.POLL_INITIAL_INTERVAL_SECONDS", 1.0),
            pytest.raises(TimeoutError, match="did not complete"),
        ):
            await self._executor()._poll_action_result(client, "action-5")

    async def test_respects_poll_timeout_param(self):
        # The explicit poll_timeout arg bounds the loop, independent of the
        # module-level POLL_TIMEOUT_SECONDS default.
        client = AsyncMock()
        client.get.return_value = {"status": "RUNNING"}

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
            patch(f"{_MODULE}.POLL_INITIAL_INTERVAL_SECONDS", 1.0),
            pytest.raises(TimeoutError, match="did not complete within 2.0s"),
        ):
            await self._executor()._poll_action_result(client, "action-pt", poll_timeout=2.0)

    async def test_polls_until_completed(self):
        client = AsyncMock()
        client.get.side_effect = [
            {"status": "RUNNING"},
            {"status": "RUNNING"},
            {"status": "COMPLETED", "result": {"done": True}},
        ]

        with patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock):
            result = await self._executor()._poll_action_result(client, "action-6")

        assert result == {"done": True}
        assert client.get.await_count == 3

    async def test_raises_on_unexpected_status(self):
        client = AsyncMock()
        client.get.return_value = {"status": "UNKNOWN_STATE"}

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
            pytest.raises(RuntimeError, match="unexpected status"),
        ):
            await self._executor()._poll_action_result(client, "action-7")

    async def test_keeps_polling_through_5xx(self):
        # A transient 5xx while polling must not fail the action; polling
        # resumes and picks up the terminal status once the server recovers.
        client = AsyncMock()
        client.get.side_effect = [
            {"status": "RUNNING"},
            _http_error(500),
            _http_error(503),
            {"status": "COMPLETED", "result": {"done": True}},
        ]

        with patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock):
            result = await self._executor()._poll_action_result(client, "action-5xx")

        assert result == {"done": True}
        assert client.get.await_count == 4

    async def test_persistent_5xx_times_out_within_poll_budget(self):
        # If the server never recovers, polling is still bounded by poll_timeout
        # and surfaces a TimeoutError rather than looping forever.
        client = AsyncMock()
        client.get.side_effect = _http_error(502)

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
            patch(f"{_MODULE}.POLL_INITIAL_INTERVAL_SECONDS", 1.0),
            pytest.raises(TimeoutError, match="did not complete within 2.0s"),
        ):
            await self._executor()._poll_action_result(client, "action-5xx-forever", poll_timeout=2.0)

    async def test_non_5xx_during_poll_propagates(self):
        # A 4xx (non-transient) while polling should surface, not be swallowed.
        client = AsyncMock()
        client.get.side_effect = _http_error(404)

        with (
            patch(f"{_MODULE}.asyncio.sleep", new_callable=AsyncMock),
            pytest.raises(HttpClientError, match="HTTP 404"),
        ):
            await self._executor()._poll_action_result(client, "action-4xx")


class TestChannelContextOnApiCall:
    """The SDK resolves the caller's channel context once and attaches it to the POST
    /actions body, so individual actions don't each have to send it."""

    async def _sent_channel_context(self, cid: str, **extra_env: str) -> dict:
        env = {
            "ZAMP_BASE_URL": "https://api.zamp.test",
            "ZAMP_AUTH_TOKEN": "tok",
            "ZAMP_CHANNEL_TYPE": "conversation",
            "ZAMP_CHANNEL_ID": cid,
            "ZAMP_STREAMING_ID": "s",
            "ZAMP_MESSAGE_ID": "m",
            "ZAMP_TOOL_CALL_ID": "t",
            "ZAMP_RUN_ID": "r",
            **extra_env,
        }
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-1"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}
        with (
            patch.dict("os.environ", env, clear=True),
            patch(f"{_MODULE}.HttpClient", return_value=mock_client),
        ):
            await ActionExecutor.execute("some_action", {"p": 1})
        return mock_client.post.call_args.kwargs["data"]["channel_context"]

    async def test_sandbox_execute_attaches_channel_context_to_body(self):
        """A sync call's context is exactly the six channel fields — the same payload as
        before ``tool_execution_mode`` existed."""
        cid = str(uuid.uuid4())
        cc = await self._sent_channel_context(cid)
        assert cc == {
            "channel_type": "conversation",
            "channel_id": cid,
            "streaming_id": "s",
            "message_id": "m",
            "tool_call_id": "t",
            "run_id": "r",
        }

    async def test_async_call_sends_tool_execution_mode(self):
        cc = await self._sent_channel_context(str(uuid.uuid4()), ZAMP_TOOL_EXECUTION_MODE="async")
        assert cc["tool_execution_mode"] == "async"

    async def test_sandbox_execute_omits_channel_context_when_env_incomplete(self):
        # Only channel type/id in the env (no streaming/message/tool/run) -> no valid
        # ChannelContext -> nothing attached; the action still goes through.
        env = {
            "ZAMP_BASE_URL": "https://api.zamp.test",
            "ZAMP_AUTH_TOKEN": "tok",
            "ZAMP_CHANNEL_TYPE": "conversation",
            "ZAMP_CHANNEL_ID": str(uuid.uuid4()),
        }
        mock_client = AsyncMock()
        mock_client.post.return_value = {"id": "action-1"}
        mock_client.get.return_value = {"status": "COMPLETED", "result": None}
        with (
            patch.dict("os.environ", env, clear=True),
            patch(f"{_MODULE}.HttpClient", return_value=mock_client),
        ):
            await ActionExecutor.execute("some_action", {"p": 1})
        assert "channel_context" not in mock_client.post.call_args.kwargs["data"]


class _Weird:
    def __str__(self) -> str:
        return "<weird>"


def test_capture_action_step_serializable_result_stored_asis():
    start_log_capture()
    ActionExecutor._capture_action_step("act", {"a": 1}, {"ok": True})
    steps = drained_steps()
    assert steps[0]["output"] == {"ok": True}


def test_capture_action_step_stringifies_values_json_cannot_carry():
    start_log_capture()
    ActionExecutor._capture_action_step("act", {"at": _Weird()}, {"rows": [{"n": 1}], "at": _Weird()})
    (step,) = drained_steps()
    assert step["input"] == {"at": "<weird>"}
    assert step["output"] == {"rows": [{"n": 1}], "at": "<weird>"}


def test_capture_action_step_records_a_stand_in_line_for_a_circular_result():
    start_log_capture()
    cyc: dict = {}
    cyc["self"] = cyc
    with patch("zamp_sdk.capture.step_capture.logger") as logger:
        ActionExecutor._capture_action_step("act", {"a": 1}, cyc)
    (step,) = drained_steps()
    assert step == {
        "sdk_version": __version__,
        "event": "action",
        "name": "act",
        "capture_error": "ValueError: Circular reference detected",
    }
    assert logger.warning.call_count == 1
    assert logger.warning.call_args.kwargs["name"] == "act"


def test_a_failed_call_with_unserializable_params_keeps_its_error_in_the_stand_in_line():
    start_log_capture()
    cyc: dict = {}
    cyc["self"] = cyc
    ActionExecutor._capture_action_step("act", cyc, None, error=RuntimeError("down"))
    (step,) = drained_steps()
    assert step["name"] == "act"
    assert step["error"] == "down"
    assert "input" not in step


def test_capture_action_step_serializes_exactly_once():
    start_log_capture()
    with patch("zamp_sdk.capture.step_capture.json.dumps", wraps=json.dumps) as dumps:
        ActionExecutor._capture_action_step("act", {"a": 1}, {"ok": True})
    assert dumps.call_count == 1
    assert not hasattr(_action_executor_module, "json")


def test_capture_action_step_line_is_byte_compatible_with_the_dict_encoding():
    start_log_capture()
    ActionExecutor._capture_action_step("act", {"a": 1}, {"ok": True})
    expected = json.dumps(
        {"sdk_version": __version__, "event": "action", "name": "act", "input": {"a": 1}, "output": {"ok": True}},
        default=str,
    )
    assert drain_log_capture() == [expected]


def test_capture_action_step_is_a_snapshot_of_the_value_at_capture_time():
    start_log_capture()
    result = {"rows": [1]}
    ActionExecutor._capture_action_step("act", {"a": 1}, result)
    result["rows"].append(2)
    result["extra"] = True
    (step,) = drained_steps()
    assert step["output"] == {"rows": [1]}


def test_capture_action_step_records_the_error_of_a_failed_call():
    start_log_capture()
    ActionExecutor._capture_action_step("act", {"a": 1}, None, error=RuntimeError("down"))
    (step,) = drained_steps()
    assert step["error"] == "down"
    assert "output" not in step


class _HostileDict(dict):
    """A mapping that raises while being inspected, not while being serialized."""

    def items(self):  # type: ignore[override]
        raise RuntimeError("boom")


def test_capture_action_step_never_raises_into_the_caller():
    """The action has already succeeded and its result is about to be returned, so a value
    that misbehaves under inspection must cost the log line and nothing else."""
    start_log_capture()
    ActionExecutor._capture_action_step("act", _HostileDict(a=1), {"ok": True})
    (step,) = drained_steps()
    assert step["name"] == "act"
    assert step["capture_error"] == "RuntimeError: boom"


def test_capture_action_step_never_raises_on_a_hostile_result():
    start_log_capture()
    ActionExecutor._capture_action_step("act", {"a": 1}, _HostileDict(b=2))
    (step,) = drained_steps()
    assert step["capture_error"] == "RuntimeError: boom"


class TestCaptureIsFailSafe:
    """Capture runs after the action has already succeeded and its result is about to be
    returned, so no failure inside it may change what the caller sees. Each dependency and
    helper is broken in turn - a guard that only covers the paths we thought of is not a
    guard."""

    @pytest.mark.parametrize("dependency", ["capture_active", "capture_step"])
    def test_a_broken_capture_dependency_is_swallowed(self, dependency):
        start_log_capture()
        with patch(f"{_MODULE}.{dependency}", side_effect=RuntimeError("boom")):
            ActionExecutor._capture_action_step("act", {"a": 1}, {"ok": True})

    def test_the_swallowed_failure_is_logged_once_naming_the_action(self):
        start_log_capture()
        with (
            patch(f"{_MODULE}.capture_step", side_effect=RuntimeError("boom")),
            patch(f"{_MODULE}.logger") as logger,
        ):
            ActionExecutor._capture_action_step("charge_card", {"a": 1}, {"ok": True})
        assert logger.warning.call_count == 1
        assert logger.warning.call_args.kwargs["action_name"] == "charge_card"

    def test_a_failed_capture_leaves_the_buffer_usable(self):
        """A broken step must not poison the buffer for the steps that follow."""
        start_log_capture()
        with patch(f"{_MODULE}.capture_step", side_effect=RuntimeError("boom")):
            ActionExecutor._capture_action_step("bad", {"a": 1}, {"ok": True})
        ActionExecutor._capture_action_step("good", {"b": 2}, {"ok": True})
        steps = drained_steps()
        assert [s["name"] for s in steps] == ["good"]

    async def test_execute_still_returns_its_result_when_capture_explodes(self, monkeypatch):
        """The property that actually matters: a caller gets the action's result even if
        every part of the capture is broken."""
        sentinel = {"invoice": "INV-1"}

        async def dispatch(request):
            return sentinel

        monkeypatch.setattr(ActionExecutor, "_execute_via_api", staticmethod(dispatch))
        start_log_capture()
        with patch(f"{_MODULE}.capture_step", side_effect=RuntimeError("boom")):
            result = await ActionExecutor.execute("get_invoice", {"id": "1"})
        assert result is sentinel

    async def test_execute_still_propagates_a_real_action_failure(self, monkeypatch):
        """The guard must not swallow the action's own error - only the capture's."""

        async def dispatch(request):
            raise HttpClientError("upstream down")

        monkeypatch.setattr(ActionExecutor, "_execute_via_api", staticmethod(dispatch))
        start_log_capture()
        with pytest.raises(HttpClientError, match="upstream down"):
            await ActionExecutor.execute("get_invoice", {"id": "1"})


async def test_execute_returns_the_result_when_its_step_cannot_be_serialized(monkeypatch):
    cyc: dict = {}
    cyc["self"] = cyc

    async def dispatch(request):
        return cyc

    monkeypatch.setattr(ActionExecutor, "_execute_via_api", staticmethod(dispatch))
    start_log_capture()
    assert await ActionExecutor.execute("get_invoice", {"id": "1"}) is cyc
    (step,) = drained_steps()
    assert step["name"] == "get_invoice"
    assert step["capture_error"] == "ValueError: Circular reference detected"


async def test_gateway_does_not_receive_rerun_chain_id(monkeypatch):
    monkeypatch.setenv("ZAMP_RERUN_CHAIN_ID", "chain-1")
    gateway = AsyncMock(return_value="g")
    request = ActionRequest(action_name="a", params={})

    await ActionExecutor._execute_via_gateway(request, gateway)

    assert "rerun_chain_id" not in gateway.call_args.kwargs
    assert "rerun_chain_id" not in gateway.call_args.args[1]
