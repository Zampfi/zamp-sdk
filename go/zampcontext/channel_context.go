package zampcontext

import (
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
)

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

// MarshalJSON leaves out a tool_execution_mode of "sync", which is what the platform takes a missing
// one for.
func (c ChannelContext) MarshalJSON() ([]byte, error) {
	type plain ChannelContext
	p := plain(c)
	if p.ToolExecutionMode == ToolExecutionModeSync {
		p.ToolExecutionMode = ""
	}
	return pyjson.Marshal(p)
}
