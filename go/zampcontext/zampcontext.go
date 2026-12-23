// Package zampcontext is the run a program executes in, as the platform injects it: the ZAMP_*
// environment variables, the channel context SDK output attaches to, the branch, eval trial and
// mock case. The Go counterpart of the Python SDK's zamp_sdk.context (named zampcontext so that it
// does not clash with Go's own context package), for the API host only (the context an ActionsHub
// workflow binds in-process exists only in Pantheon's Python workers).
//
// Every reader takes a context.Context: the environment is os.Getenv unless WithEnv put another
// lookup on the context (a test, or a program that hosts several runs).
package zampcontext

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
)

// Environment variable names (the Python SDK's zamp_sdk.context.env). EnvLogLevel, EnvLogEnabled
// and EnvAutoActionLogs are names only: the Python SDK's logging module reads them, and nothing in
// Go does.
const (
	EnvChannelType       = "ZAMP_CHANNEL_TYPE"
	EnvChannelId         = "ZAMP_CHANNEL_ID"
	EnvStreamingId       = "ZAMP_STREAMING_ID"
	EnvMessageId         = "ZAMP_MESSAGE_ID"
	EnvToolCallId        = "ZAMP_TOOL_CALL_ID"
	EnvRerunChainId      = "ZAMP_RERUN_CHAIN_ID"
	EnvRunId             = "ZAMP_RUN_ID"
	EnvToolExecutionMode = "ZAMP_TOOL_EXECUTION_MODE"
	EnvExecutionHost     = "ZAMP_SDK_EXECUTION_HOST"
	EnvBranchId          = "ZAMP_BRANCH_ID"
	EnvDbBranchMode      = "ZAMP_DB_BRANCH_MODE"
	EnvEnvironment       = "ZAMP_ENVIRONMENT"
	EnvEvalTrialId       = "ZAMP_EVAL_TRIAL_ID"
	EnvMockCaseId        = "ZAMP_MOCK_CASE_ID"
	EnvLogLevel          = "ZAMP_LOG_LEVEL"
	EnvLogEnabled        = "ZAMP_LOG_ENABLED"
	EnvAutoActionLogs    = "ZAMP_AUTO_ACTION_LOGS"
	EnvBaseUrl           = "ZAMP_BASE_URL"
	EnvAuthToken         = "ZAMP_AUTH_TOKEN"
)

// Getenv reads one environment variable ("" when unset).
type Getenv func(key string) string

type envKey struct{}

// WithEnv returns ctx whose SDK calls read the run environment through getenv instead of
// os.Getenv.
func WithEnv(ctx context.Context, getenv Getenv) context.Context {
	return context.WithValue(ctx, envKey{}, getenv)
}

// Env is the run environment of ctx.
func Env(ctx context.Context) Getenv {
	if ctx != nil {
		if g, ok := ctx.Value(envKey{}).(Getenv); ok && g != nil {
			return g
		}
	}
	return os.Getenv
}

// ExecutionHost is the runtime hosting the process.
type ExecutionHost string

const (
	// ExecutionHostApi: no local orchestrator; actions go to the Zamp API. The default, and the
	// only host the Go SDK runs on.
	ExecutionHostApi ExecutionHost = "api"
	// ExecutionHostActionsHub: an ActionsHub in-process (zamp-executor). Pantheon's Python
	// workers only.
	ExecutionHostActionsHub ExecutionHost = "actions_hub"
)

// CurrentExecutionHost reads ZAMP_SDK_EXECUTION_HOST, defaulting to ExecutionHostApi. An unknown
// value is an error with the Python SDK's text, since a typo would change the transport silently.
func CurrentExecutionHost(ctx context.Context) (ExecutionHost, error) {
	raw := Env(ctx)(EnvExecutionHost)
	if strings.TrimSpace(raw) == "" {
		return ExecutionHostApi, nil
	}
	switch h := ExecutionHost(strings.ToLower(strings.TrimSpace(raw))); h {
	case ExecutionHostApi, ExecutionHostActionsHub:
		return h, nil
	}
	return "", fmt.Errorf("%s=%s is not a known execution host (expected one of: %s, %s)",
		EnvExecutionHost, pyjson.ReprString(raw), ExecutionHostActionsHub, ExecutionHostApi)
}

// ChannelType is where a context originates.
type ChannelType string

const (
	ChannelTypeConversation ChannelType = "conversation"
	ChannelTypeTask         ChannelType = "task"
)

// ToolExecutionMode is how the tool call a context belongs to runs.
type ToolExecutionMode string

const (
	ToolExecutionModeSync  ToolExecutionMode = "sync"
	ToolExecutionModeAsync ToolExecutionMode = "async"
)

// ChannelContext is the channel SDK output attaches to; sent with every action call so the
// platform can stamp it into the action's params. All six channel fields or none.
type ChannelContext struct {
	ChannelType       ChannelType       `json:"channel_type"`
	ChannelId         string            `json:"channel_id"`
	StreamingId       string            `json:"streaming_id"`
	MessageId         string            `json:"message_id"`
	ToolCallId        string            `json:"tool_call_id"`
	RunId             string            `json:"run_id"`
	ToolExecutionMode ToolExecutionMode `json:"tool_execution_mode,omitempty"`
}

// MarshalJSON writes the Python SDK's model_dump(mode="json", exclude_defaults=True): the
// default tool_execution_mode "sync" is left out.
func (c ChannelContext) MarshalJSON() ([]byte, error) {
	type plain ChannelContext
	p := plain(c)
	if p.ToolExecutionMode == ToolExecutionModeSync {
		p.ToolExecutionMode = ""
	}
	return pyjson.Marshal(p)
}

// ResolveContext is the agent context the runtime injected: only the variables that are set,
// keyed as the platform names them (channel_type, channel_id, streaming_id, message_id,
// tool_call_id, run_id, tool_execution_mode).
func ResolveContext(ctx context.Context) map[string]string {
	getenv := Env(ctx)
	out := map[string]string{}
	for _, f := range [...][2]string{
		{"channel_type", EnvChannelType}, {"channel_id", EnvChannelId}, {"streaming_id", EnvStreamingId},
		{"message_id", EnvMessageId}, {"tool_call_id", EnvToolCallId}, {"run_id", EnvRunId},
		{"tool_execution_mode", EnvToolExecutionMode},
	} {
		if v := getenv(f[1]); v != "" {
			out[f[0]] = v
		}
	}
	return out
}

var hyphenatedUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// canonicalUUID gives a UUID in its usual form (lower case, 8-4-4-4-12), and whether s is one.
// It takes the forms pydantic's UUID takes: 32 hex digits, or 8-4-4-4-12 bare, in braces, or
// after "urn:uuid:".
func canonicalUUID(s string) (string, bool) {
	switch {
	case len(s) == 32:
		s = s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
	case strings.HasPrefix(s, "urn:uuid:"):
		s = strings.TrimPrefix(s, "urn:uuid:")
	case strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}"):
		s = s[1 : len(s)-1]
	}
	s = strings.ToLower(s)
	return s, hyphenatedUUID.MatchString(s)
}

// ResolveChannelContext is the caller's full channel context, or nil. Best effort: anything
// partial or invalid is nil, so the action goes through without one (the Python SDK validates
// the same fields with pydantic: channel_type conversation|task, channel_id a UUID, sent in
// canonical form, tool_execution_mode sync|async).
func ResolveChannelContext(ctx context.Context) *ChannelContext {
	v := ResolveContext(ctx)
	for _, k := range []string{"channel_type", "channel_id", "streaming_id", "message_id", "tool_call_id", "run_id"} {
		if v[k] == "" {
			return nil
		}
	}
	ct := ChannelType(v["channel_type"])
	if ct != ChannelTypeConversation && ct != ChannelTypeTask {
		return nil
	}
	channelID, ok := canonicalUUID(v["channel_id"])
	if !ok {
		return nil
	}
	mode := ToolExecutionMode(v["tool_execution_mode"])
	switch mode {
	case "":
		mode = ToolExecutionModeSync
	case ToolExecutionModeSync, ToolExecutionModeAsync:
	default:
		return nil
	}
	return &ChannelContext{
		ChannelType: ct, ChannelId: channelID,
		StreamingId: v["streaming_id"], MessageId: v["message_id"], ToolCallId: v["tool_call_id"], RunId: v["run_id"],
		ToolExecutionMode: mode,
	}
}

// CurrentBranchContext is the branch the run executes in: branch_id, db_branch_mode and
// environment, each only when set; empty unless a branch is set.
func CurrentBranchContext(ctx context.Context) map[string]string {
	getenv := Env(ctx)
	out := map[string]string{}
	if getenv(EnvBranchId) == "" {
		return out
	}
	for _, f := range [...][2]string{{"branch_id", EnvBranchId}, {"db_branch_mode", EnvDbBranchMode}, {"environment", EnvEnvironment}} {
		if v := getenv(f[1]); v != "" {
			out[f[0]] = v
		}
	}
	return out
}

// CurrentEvalTrialId is the eval trial the run executes in, or "".
func CurrentEvalTrialId(ctx context.Context) string { return Env(ctx)(EnvEvalTrialId) }

// CurrentMockCaseId is the mock case the run executes in, or "".
func CurrentMockCaseId(ctx context.Context) string { return Env(ctx)(EnvMockCaseId) }
