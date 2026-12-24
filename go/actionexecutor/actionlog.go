package actionexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/constants"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/executor"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/logging"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

// executeAndShow runs the call and decodes its result into out, unless out is nil. It halts the
// program when the call needs approval. The call is shown as a block in the live message when the
// run, or logAction, says so; a result that does not fit out closes the block as failed.
func executeAndShow(ctx context.Context, req executor.Request, out any, logAction *bool) (json.RawMessage, error) {
	var block *actionLog
	if canEmit(ctx, req.Config, req.ChannelContext) && shouldLog(ctx, req.Action, logAction) {
		block = openActionLog(ctx, req)
	}
	result, err := executor.Execute(ctx, req)
	if err == nil && out != nil {
		if err = pyjson.Unmarshal(result, out); err != nil {
			err = fmt.Errorf("decoding the result of %s: %w", req.Action, err)
		}
	}
	var approval *executor.ApprovalRequiredError
	switch {
	case errors.As(err, &approval):
		// Returns only when a test replaced the exit.
		executor.HaltForApproval(approval, func() { block.close(ctx, "Waiting for approval") })
	case err != nil:
		block.close(ctx, "FAILED: "+err.Error())
	default:
		block.close(ctx, result)
	}
	return result, err
}

// canEmit: a block for this call can be shown, and in the right place. A block is a call of its
// own, sent with the run's environment, and needs a channel to appear in. The call has to go to
// that same deployment with that same token, or its input and result would be shown to another
// tenant.
func canEmit(ctx context.Context, cfg executor.SdkConfig, channel *zampcontext.ChannelContext) bool {
	return channel != nil && executor.IsAmbientDeployment(ctx, cfg) && cfg.AuthToken == zampcontext.Env(ctx)(zampcontext.EnvAuthToken)
}

// shouldLog: this call gets a block. The first check comes before what the caller asks for:
// showing an emit_log call would send another.
func shouldLog(ctx context.Context, action string, logAction *bool) bool {
	if slices.Contains(constants.NonLoggableActions, action) {
		return false
	}
	if logAction != nil {
		return *logAction
	}
	return logging.CurrentLoggingConfig(ctx).AutoActionLogs
}

// actionLog is the block that shows one action call. A nil one is a call that is not shown.
type actionLog struct{ id, action string }

// openActionLog shows the call as running. It is nil when the block did not arrive: a result under
// a call that never appeared would read as the result of nothing.
func openActionLog(ctx context.Context, req executor.Request) *actionLog {
	id := executor.NewEmitID()
	input, _ := pyjson.Dumps(req.Params) // ExecuteRaw has encoded them already
	block := &logging.ToolUseContentBlock{Id: &id, Name: &req.Action, DisplayTitle: req.Summary, InputJson: &input}
	if !logging.EmitLog(shown(ctx), block).Ok {
		return nil
	}
	return &actionLog{id, req.Action}
}

// close completes the block with what the call gave. An open block shows as running forever.
func (l *actionLog) close(ctx context.Context, content any) {
	if l != nil {
		logging.EmitToolResult(shown(ctx), l.id, content, logging.Name(l.action))
	}
}

// shown is ctx with the default logging rules, under which a block is always sent: the level the
// program sets is for its own lines, and shouldLog has already decided about this one.
func shown(ctx context.Context) context.Context { return logging.BindLoggingConfig(ctx, nil) }
