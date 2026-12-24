// Package logging streams content blocks into the running agent's live message: the Go counterpart
// of the Python SDK's zamp_sdk.logging. Each block is one emit_log platform action.
//
//	logging.EmitText(ctx, "Fetched 30/120 events")
//
//	id := logging.EmitToolUse(ctx, "LIST_EVENTS", logging.DisplayTitle("Fetching events"))
//	// ... do the work ...
//	logging.EmitToolResult(ctx, id, events, logging.Name("LIST_EVENTS"))
//
// An emit never fails the program: what went wrong is in its EmitLogResult.
//
// Where Python keeps the run's logging rules in a context variable, Go keeps them on the
// context.Context: BindLoggingConfig, ConfigureLogging and ConfigureAutoActionLogs return the
// context to use from there on.
//
// Lines the Python SDK prints through its logger (each EmitText, EmitInfo, EmitDebug and EmitError
// line that is shown, and a warning for a block that did not arrive) go to log/slog's default
// logger, with the SDK's version as sdk_version. Python's step capture is not here: only an
// ActionsHub host reads what it records.
package logging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"unicode/utf8"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/core"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/logger"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/wire"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

// The options are the Python SDK's keyword arguments; an option's type says which function takes it.
// Python's auto is not here: it marks the blocks the SDK sends for an action call, which package
// actionexecutor does itself.
type (
	// LevelOption is an option of EmitLog and of ConfigureLogging.
	LevelOption LogLevel
	// ConfigureOption is an option of ConfigureLogging.
	ConfigureOption interface{ configure(*LoggingConfig) error }
	// ToolUseOption is an option of EmitToolUse.
	ToolUseOption func(*ToolUseContentBlock) error
	// ToolResultOption is an option of EmitToolResult.
	ToolResultOption func(*ToolResultContentBlock)
)

// Level is a line's level (EmitLog; without it LogLevelInfo), or the lowest level to show
// (ConfigureLogging). Any casing is read; in Python by configure_logging only, and emit_log takes a
// LogLevel.
func Level(level LogLevel) LevelOption { return LevelOption(level) }

// DisplayTitle is the block's header, a short summary for a person.
func DisplayTitle(title string) ToolUseOption {
	return func(b *ToolUseContentBlock) error { b.DisplayTitle = &title; return nil }
}

// Input is the tool's input, a struct or a map; it is sent as JSON text.
func Input(input any) ToolUseOption {
	return func(b *ToolUseContentBlock) error {
		text, err := pyjson.Dumps(input)
		if err != nil {
			return fmt.Errorf("encoding the input of %s: %w", *b.Name, err)
		}
		if !pyjson.IsNull(json.RawMessage(text)) {
			b.InputJson = &text
		}
		return nil
	}
}

// Id is the block's id instead of a new one.
func Id(id string) ToolUseOption {
	return func(b *ToolUseContentBlock) error { b.Id = &id; return nil }
}

// Name is the tool's name, recommended so that both halves of a call look the same.
func Name(name string) ToolResultOption {
	return func(b *ToolResultContentBlock) { b.Name = &name }
}

// EmitLogResult is the outcome of an emit: Ok is false on failure, with the reason in Error. A line
// the run's rules hide is no failure: Ok is true and nothing was sent.
type EmitLogResult struct {
	Ok     bool
	Result json.RawMessage // what the platform answered; nil when nothing was sent
	Error  string
}

// EmitLog appends one block to the agent's live message, if the run shows its Level. It fills in
// what the block leaves out, in the block itself, so give each call a block of its own: a block
// without a ParentBlockId gets the running tool's id (ZAMP_TOOL_CALL_ID), and the blocks of parallel
// tool calls stay with their own.
func EmitLog(ctx context.Context, block ContentBlock, opts ...LevelOption) EmitLogResult {
	level := LogLevelInfo
	for _, opt := range opts {
		var err error
		if level, err = parseLevel(LogLevel(opt)); err != nil {
			return EmitLogResult{Error: err.Error()}
		}
	}
	if !shouldEmit(ctx, level) {
		return EmitLogResult{Ok: true}
	}
	return emit(ctx, block)
}

func emit(ctx context.Context, block ContentBlock) EmitLogResult {
	result, err := send(ctx, block)
	if err != nil {
		logger.Default().WarnContext(ctx, "emit_log failed", "error", err)
		return EmitLogResult{Error: err.Error()}
	}
	return EmitLogResult{Ok: true, Result: result}
}

// send runs the emit_log action. It goes to package core and not to actionexecutor, which imports
// this package to show its calls.
func send(ctx context.Context, block ContentBlock) (json.RawMessage, error) {
	if block == nil || reflect.ValueOf(block).IsNil() {
		return nil, errors.New("there is no block to emit: it is nil")
	}
	block.setDefaults(zampcontext.Env(ctx)(zampcontext.EnvToolCallId))
	if err := core.CheckHost(ctx); err != nil {
		return nil, err
	}
	cfg, err := core.ResolveConfig(ctx, "", "")
	if err != nil {
		return nil, err
	}
	summary := "Emit log to current agent context"
	result, err := core.Execute(ctx, core.Request{
		Action: wire.EmitLogAction, Params: map[string]any{"block": block}, Config: cfg,
		ChannelContext: zampcontext.ResolveChannelContext(ctx), Summary: &summary,
	})
	var approval *core.ApprovalRequiredError
	if errors.As(err, &approval) {
		core.HaltForApproval(approval, func() {})
	}
	return result, err
}

// EmitText shows a progress line in the agent's live message. EmitInfo does the same here; they
// differ only on Python's ActionsHub host, which also keeps an EmitInfo line in the run's log file.
func EmitText(ctx context.Context, content string) EmitLogResult {
	return emitLine(ctx, "emit_text", LogLevelInfo, slog.LevelInfo, content)
}

// EmitInfo shows an informational line.
func EmitInfo(ctx context.Context, content string) EmitLogResult {
	return emitLine(ctx, "emit_info", LogLevelInfo, slog.LevelInfo, content)
}

// EmitDebug shows a diagnostic line, hidden unless the run's level is LogLevelDebug: the line to
// leave in the code.
func EmitDebug(ctx context.Context, content string) EmitLogResult {
	return emitLine(ctx, "emit_debug", LogLevelDebug, slog.LevelDebug, content)
}

// EmitError shows a failure line. It is above every level that can be set, so only Enabled(false)
// hides it.
func EmitError(ctx context.Context, content string) EmitLogResult {
	return emitLine(ctx, "emit_error", LogLevelError, slog.LevelWarn, content)
}

func emitLine(ctx context.Context, event string, level LogLevel, printed slog.Level, content string) EmitLogResult {
	if !shouldEmit(ctx, level) {
		return EmitLogResult{Ok: true}
	}
	logger.Default().Log(ctx, printed, event, "content", content)
	return emit(ctx, &TextContentBlock{Content: &content})
}

// EmitToolUse shows a tool call as running and returns the block's id, which EmitToolResult closes
// it with. The id comes back whether or not the block arrived; a failure is logged, and an Input
// that JSON cannot hold is one (Python raises).
func EmitToolUse(ctx context.Context, name string, opts ...ToolUseOption) string {
	block := &ToolUseContentBlock{Name: &name}
	var failed error
	for _, opt := range opts {
		failed = errors.Join(failed, opt(block))
	}
	if block.Id == nil || *block.Id == "" {
		id := wire.NewEmitID()
		block.Id = &id
	}
	if failed != nil {
		logger.Default().WarnContext(ctx, "emit_log failed", "error", failed)
		return *block.Id
	}
	EmitLog(ctx, block)
	return *block.Id
}

// EmitToolResult completes the block EmitToolUse opened with id. Pass the value the work gave. It is
// shown as Python shows it: nil as "Success (no output)", a string as it is, an object or a list as
// indented JSON, a number or a boolean as Python's str() of it, an error as its text.
//
// Two kinds of value read otherwise than in Python. Bytes are shown as their text, or in base64 when
// they are not text (Python: b'...'). A value that JSON has no form for, such as a map with a NaN in
// it, is shown as package fmt prints it.
func EmitToolResult(ctx context.Context, id string, content any, opts ...ToolResultOption) EmitLogResult {
	text := stringifyToolResult(content)
	block := &ToolResultContentBlock{Id: &id, Content: &text}
	for _, opt := range opts {
		opt(block)
	}
	return EmitLog(ctx, block)
}

func stringifyToolResult(content any) string {
	switch v := content.(type) {
	case error:
		return v.Error() // its JSON would be {}
	case []byte:
		if v != nil && utf8.Valid(v) {
			return string(v)
		}
	}
	raw, err := pyjson.Marshal(content)
	if err != nil {
		return fmt.Sprint(content)
	}
	if pyjson.IsNull(raw) {
		return "Success (no output)"
	}
	return pyjson.Display(raw)
}
