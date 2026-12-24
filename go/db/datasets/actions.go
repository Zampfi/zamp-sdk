package datasets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
)

type executeParams struct {
	Statements    []wireStmt `json:"statements"`
	MaxResultRows *int       `json:"max_result_rows,omitempty"`
}

// call runs one agent-DB action and returns the answer inside it. Every failure is an *AgentDbError,
// except two that come back as they are: the caller's own cancellation or deadline (ctx), and a poll
// that ran out of time. In both the statement may have committed.
func call(ctx context.Context, action string, params any, mode actionexecutor.ExecutionMode) (json.RawMessage, error) {
	raw, err := actionexecutor.ExecuteRaw(ctx, action, params, actionexecutor.WithExecutionMode(mode))
	if err != nil {
		// ctx, not the error's kind: a request the platform did not answer in time also reads as a
		// deadline, and that one is a failed call (Python raises AgentDbError for it).
		if ctx.Err() != nil {
			return nil, err
		}
		var pe *actionexecutor.HttpClientError
		if errors.As(err, &pe) && pe.Kind == actionexecutor.KindTimeoutError {
			return nil, err
		}
		return nil, parseError(err.Error(), err)
	}
	top := pyjson.Object(raw)
	// A result shaped like the gateway's envelope {"id","status","result",...} is unwrapped.
	_, hasID := top["id"]
	_, hasStatus := top["status"]
	_, hasResult := top["result"]
	if hasID && hasStatus && hasResult {
		if status := pyjson.Str(top["status"]); status != string(actionexecutor.ActionStatusCompleted) {
			text := "unknown error"
			if e := top["error"]; pyjson.Truthy(e) {
				text = pyjson.Str(e)
			}
			return nil, parseError(fmt.Sprintf("Action %s %s: %s", pyjson.Str(top["id"]), status, text), nil)
		}
		raw = top["result"]
		top = pyjson.Object(raw)
	}
	// agent_db_execute_sql reports a failed body as {"success": false, "error": "..."}.
	if string(top["success"]) == "false" {
		text := action + " failed"
		if e := top["error"]; pyjson.Truthy(e) {
			text = pyjson.Str(e)
		}
		return nil, parseError(text, nil)
	}
	return raw, nil
}
