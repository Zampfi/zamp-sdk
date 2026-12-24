package zampcontext

import (
	"context"
	"os"
)

// Names of the environment variables the SDK reads. One that is set to nothing counts as not set.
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

// Env is the run environment of ctx: the lookup WithEnv put on it, else os.Getenv.
func Env(ctx context.Context) Getenv {
	if ctx != nil {
		if g, ok := ctx.Value(envKey{}).(Getenv); ok && g != nil {
			return g
		}
	}
	return os.Getenv
}
