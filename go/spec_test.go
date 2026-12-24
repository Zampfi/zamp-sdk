package zamp_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/db/datasets"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/constants"
	"github.com/Zampfi/zamp-sdk/go/v2/logging"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

// loadSpec reads spec/wire.yaml (nested maps, two-space indent, JSON values) into "a.b" keys.
func loadSpec(t *testing.T) map[string]any {
	f, err := os.Open(filepath.Join("..", "spec", "wire.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]any{}
	var path []string
	scanner := bufio.NewScanner(f)
	for n := 1; scanner.Scan(); n++ {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		depth := (len(line) - len(strings.TrimLeft(line, " "))) / 2
		key, value, ok := strings.Cut(trimmed, ":")
		if !ok || depth > len(path) {
			t.Fatalf("wire.yaml:%d: unreadable line %q", n, line)
		}
		path = append(path[:depth], key)
		if value = strings.TrimSpace(value); value == "" {
			continue
		}
		var v any
		dec := json.NewDecoder(strings.NewReader(value))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("wire.yaml:%d: %v", n, err)
		}
		out[strings.Join(path, ".")] = v
	}
	return out
}

// pythonOnly is the keys that belong to Python modules Go does not have (PARITY.md). The Python
// SDK's test checks their values. A module that is ported takes its keys out of here.
var pythonOnly = []string{"actions.mock_call", "actions.eval_observed_step", "actions.eval_read_trace"}

// TestWireSpec: every value of spec/wire.yaml equals the Go SDK's constant, and every key is either
// checked here or listed in pythonOnly.
func TestWireSpec(t *testing.T) {
	spec := loadSpec(t)
	num := func(f float64) string { return fmt.Sprint(f) }
	got := map[string]any{
		"routes.actions": constants.ActionsRoute, "routes.action": constants.ActionsRoute + "/{id}",
		"headers.authorization": constants.HeaderAuthorization, "headers.branch_id": constants.HeaderBranchID,
		"headers.db_branch_mode": constants.HeaderDBBranchMode, "headers.environment": constants.HeaderEnvironment,
		"headers.eval_trial_id": constants.HeaderEvalTrialID, "headers.mock_case_id": constants.HeaderMockCaseID,
		"env.base_url": zampcontext.EnvBaseUrl, "env.auth_token": zampcontext.EnvAuthToken, "env.channel_type": zampcontext.EnvChannelType,
		"env.channel_id": zampcontext.EnvChannelId, "env.streaming_id": zampcontext.EnvStreamingId, "env.message_id": zampcontext.EnvMessageId,
		"env.tool_call_id": zampcontext.EnvToolCallId, "env.rerun_chain_id": zampcontext.EnvRerunChainId, "env.run_id": zampcontext.EnvRunId,
		"env.tool_execution_mode": zampcontext.EnvToolExecutionMode, "env.execution_host": zampcontext.EnvExecutionHost,
		"env.branch_id": zampcontext.EnvBranchId, "env.db_branch_mode": zampcontext.EnvDbBranchMode, "env.environment": zampcontext.EnvEnvironment,
		"env.eval_trial_id": zampcontext.EnvEvalTrialId, "env.mock_case_id": zampcontext.EnvMockCaseId, "env.log_level": zampcontext.EnvLogLevel,
		"env.log_enabled": zampcontext.EnvLogEnabled, "env.auto_action_logs": zampcontext.EnvAutoActionLogs,
		"execution_hosts.api": string(zampcontext.ExecutionHostApi), "execution_hosts.actions_hub": string(zampcontext.ExecutionHostActionsHub),
		"statuses.running": string(actionexecutor.ActionStatusRunning), "statuses.completed": string(actionexecutor.ActionStatusCompleted), "statuses.failed": string(actionexecutor.ActionStatusFailed),
		"statuses.canceled": string(actionexecutor.ActionStatusCanceled), "statuses.terminated": string(actionexecutor.ActionStatusTerminated),
		"statuses.timed_out": string(actionexecutor.ActionStatusTimedOut), "statuses.approval_required": string(actionexecutor.ActionStatusApprovalRequired),
		"execution_modes.sync": string(actionexecutor.ExecutionModeSync), "execution_modes.async": string(actionexecutor.ExecutionModeAsync),
		"execution_modes.durable": string(actionexecutor.ExecutionModeDurable), "execution_modes.inline": string(actionexecutor.ExecutionModeInline),
		"exit_codes.tool_approval": constants.ToolApprovalExitCode, "exit_codes.user_input": constants.UserInputExitCode,
		"exit_codes.user_input_failed": constants.UserInputFailedExitCode,
		"markers.tool_approval":        constants.ToolApprovalMarker, "markers.user_input": constants.UserInputMarker,
		"request.timeout_seconds":                       constants.DefaultRequestTimeout,
		"polling.initial_interval_seconds":              constants.PollInitialInterval,
		"polling.backoff_coefficient":                   num(constants.PollBackoffCoefficient),
		"polling.max_interval_seconds":                  constants.PollMaxInterval,
		"polling.timeout_seconds":                       constants.PollTimeout,
		"post_retry.initial_interval_seconds":           constants.PostRetryInitialInterval,
		"post_retry.backoff_coefficient":                num(constants.PostRetryBackoffCoefficient),
		"post_retry.max_interval_seconds":               constants.PostRetryMaxInterval,
		"post_retry.timeout_seconds":                    constants.PostRetryTimeout,
		"inline.server_default_timeout_seconds":         constants.InlineServerDefaultTimeout,
		"inline.response_grace_seconds":                 constants.InlineResponseGrace,
		"retry_policy_default.initial_interval_seconds": constants.DefaultRetryInitialInterval,
		"retry_policy_default.maximum_attempts":         constants.DefaultRetryMaximumAttempts,
		"retry_policy_default.maximum_interval_seconds": constants.DefaultRetryMaximumInterval,
		"retry_policy_default.backoff_coefficient":      num(constants.DefaultRetryBackoffCoefficient),
		"actions.emit_log":                              constants.EmitLogAction, "actions.request_user_input": constants.RequestUserInputAction,
		"actions.agent_db_execute_sql":      datasets.ActionExecuteSql,
		"actions.agent_db_describe_dataset": datasets.ActionDescribeDataset, "actions.agent_db_create_dataset": datasets.ActionCreateDataset,
		"actions.agent_db_drop_dataset":                     datasets.ActionDropDataset,
		"user_input.post_action_resume_script":              constants.PostActionResumeScript,
		"user_input.post_action_run_code_executor_workflow": constants.PostActionRunCodeExecutorWorkflow,
		"user_input.workflow_params_key":                    constants.UserInputWorkflowParamsKey,
		"user_input.awaiting_user_input_key":                constants.AwaitingUserInputKey,
		"logging.emit_id_prefix":                            constants.EmitIDPrefix, "logging.default_level": string(logging.NewLoggingConfig().Level),
		"logging.level_severity.debug": logging.LogLevelDebug.Severity(), "logging.level_severity.info": logging.LogLevelInfo.Severity(),
		"logging.level_severity.error": logging.LogLevelError.Severity(), "logging.non_loggable_actions": constants.NonLoggableActions,
		"checkpoint.dir": constants.CheckpointDir, "checkpoint.file_prefix": constants.CheckpointFilePrefix,
		"db.default_page_size": datasets.DefaultPageSize, "db.id_column": datasets.IdColumn,
		"db.api_host_default_execution_mode": string(actionexecutor.ExecutionModeInline),
	}
	for _, key := range pythonOnly {
		if _, ok := spec[key]; !ok {
			t.Errorf("%s: in pythonOnly but not in spec/wire.yaml", key)
		}
		if _, ok := got[key]; ok {
			t.Errorf("%s: in pythonOnly, but Go has a constant for it", key)
		}
		delete(spec, key)
	}
	for key, want := range spec {
		g, ok := got[key]
		if !ok {
			t.Errorf("%s: no Go constant is checked against it, and it is not in pythonOnly", key)
			continue
		}
		if !equal(want, g) {
			t.Errorf("%s: Go has %#v, spec/wire.yaml %#v", key, g, want)
		}
	}
	var extra []string
	for key := range got {
		if _, ok := spec[key]; !ok {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		t.Errorf("not in spec/wire.yaml: %v", extra)
	}
}

func equal(want, got any) bool {
	switch g := got.(type) {
	case time.Duration:
		n, ok := want.(json.Number)
		f, err := n.Float64()
		return ok && err == nil && time.Duration(f*float64(time.Second)) == g
	case int, []string:
		return fmt.Sprint(want) == fmt.Sprint(g)
	case string:
		if n, ok := want.(json.Number); ok {
			a, _ := n.Float64()
			return fmt.Sprint(a) == g
		}
		return want == g
	}
	return reflect.DeepEqual(want, got)
}

// TestModulePathCarriesTheMajorVersion: both SDKs share one version (python/pyproject.toml), and
// Go can fetch the tag go/vX.Y.Z only while the module path ends in /vX. A pull request that
// moves the version to a new major changes the module path, and every import, with it.
func TestModulePathCarriesTheMajorVersion(t *testing.T) {
	find := func(file, pattern string) string {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(pattern).FindSubmatch(data)
		if m == nil {
			t.Fatalf("%s: nothing matches %s", file, pattern)
		}
		return string(m[1])
	}
	major := find(filepath.Join("..", "python", "pyproject.toml"), `(?m)^version = "(\d+)\.`)
	if module := find("go.mod", `(?m)^module (\S+)`); !strings.HasSuffix(module, "/v"+major) {
		t.Fatalf("the version's major is %s but the module path is %s: Go could not fetch the tag go/v%s.x.y", major, module, major)
	}
}
