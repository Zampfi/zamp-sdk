package zampcontext

import (
	"context"
	"regexp"
	"strings"
)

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
// partial or invalid is nil, so the action goes through without one. Valid is a channel_type of
// conversation or task, a channel_id that is a UUID (it is sent in canonical form), and a
// tool_execution_mode of sync, async or none.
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
