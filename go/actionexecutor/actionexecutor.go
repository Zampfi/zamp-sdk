// Package actionexecutor runs platform actions on Zamp: the Go counterpart of the Python SDK's
// zamp_sdk.action_executor, on the API route (the ActionsHub and gateway routes exist only inside
// Pantheon's Python workers).
//
//	var out struct{ Rows []map[string]any `json:"rows"` }
//	err := actionexecutor.Execute(ctx, "some_action", params, &out,
//		actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline))
//
// The wire behaviour is the Python SDK's, checked by the conformance suite run against both:
//
//   - POST {base}/actions {"action_name","params","is_external_action":true,"retry_policy",...}
//     with "Authorization: Bearer <token>"; base and token default to ZAMP_BASE_URL and
//     ZAMP_AUTH_TOKEN.
//   - DURABLE (the default; SYNC and ASYNC are the same on this route): POST (a 5xx is retried:
//     1 s, x2, at most 30 s apart, for up to 1 h), then poll GET /actions/{id} (first after
//     0.1 s, x1.5, at most 30 s apart, for max(1 h, start-to-close)).
//   - INLINE: one POST, never retried; the answer is in the response.
//   - The run's channel context goes in every request. The branch, eval-trial and mock-case
//     headers go only to the deployment ZAMP_BASE_URL names.
//   - A call that needs a person's approval prints the approval marker line and exits the
//     process with code 43; the platform runs the program again once approved.
//   - With automatic action logs on (ZAMP_AUTO_ACTION_LOGS, logging.ConfigureAutoActionLogs, or
//     LogAction for one call), the call is shown as a block in the agent's live message.
package actionexecutor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/core"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

// ExecutionMode is how the platform runs the action.
type ExecutionMode = core.ExecutionMode

const (
	// ExecutionModeSync, ExecutionModeAsync and ExecutionModeDurable all run the action durably:
	// POST, then poll.
	ExecutionModeSync    = core.ExecutionModeSync
	ExecutionModeAsync   = core.ExecutionModeAsync
	ExecutionModeDurable = core.ExecutionModeDurable
	// ExecutionModeInline runs it in the API process, one attempt, answer in the POST response.
	// Each action needs a platform-side opt-in, else 422.
	ExecutionModeInline = core.ExecutionModeInline
)

// ActionStatus is where an action stands, as the platform reports it.
type ActionStatus = core.ActionStatus

const (
	ActionStatusRunning          = core.ActionStatusRunning
	ActionStatusCompleted        = core.ActionStatusCompleted
	ActionStatusFailed           = core.ActionStatusFailed
	ActionStatusCanceled         = core.ActionStatusCanceled
	ActionStatusTerminated       = core.ActionStatusTerminated
	ActionStatusTimedOut         = core.ActionStatusTimedOut
	ActionStatusApprovalRequired = core.ActionStatusApprovalRequired
)

// RetryPolicy is the Temporal retry policy sent with every call.
type RetryPolicy = core.RetryPolicy

// RetryPolicyDefault is RetryPolicy.default(): 3 attempts, 30 s apart, x1.5, at most 15 min apart.
func RetryPolicyDefault() RetryPolicy { return core.DefaultRetryPolicy() }

// SdkConfig is where a call goes and with what identity. As in the Python SDK no call takes one:
// BaseUrl and AuthToken set the two per call.
type SdkConfig = core.SdkConfig

// HttpClientError is a failed call. Kind names the exception class the Python SDK raises
// (HttpClientError, RuntimeError, TimeoutError, KeyError, ValueError) and Message is its text: Go
// has this one error type for all of them.
type HttpClientError = core.HttpClientError

// Kinds of an HttpClientError.
const (
	KindHttpClientError = core.KindHttpClientError
	KindRuntimeError    = core.KindRuntimeError
	KindTimeoutError    = core.KindTimeoutError
	KindKeyError        = core.KindKeyError
	KindValueError      = core.KindValueError
)

// Option changes one call.
type Option func(*options)

type options struct {
	executionMode ExecutionMode
	summary       *string
	startToClose  time.Duration
	stcSet        bool
	retryPolicy   *RetryPolicy
	baseURL       string
	authToken     string
	logAction     *bool
}

// WithExecutionMode sets the execution mode (default ExecutionModeDurable). It is the one option
// with a "With": ExecutionMode is the type.
func WithExecutionMode(mode ExecutionMode) Option {
	return func(o *options) { o.executionMode = mode }
}

// Summary says in plain words what the call does; it is sent with the request, and is the title of
// the call's log block.
func Summary(summary string) Option { return func(o *options) { o.summary = &summary } }

// ActionStartToCloseTimeout gives the action d instead of the platform default; d must be positive.
func ActionStartToCloseTimeout(d time.Duration) Option {
	return func(o *options) { o.startToClose, o.stcSet = d, true }
}

// ActionRetryPolicy overrides the retry policy sent with the call.
func ActionRetryPolicy(policy RetryPolicy) Option {
	return func(o *options) { o.retryPolicy = &policy }
}

// BaseUrl sends this call to url instead of ZAMP_BASE_URL.
func BaseUrl(url string) Option { return func(o *options) { o.baseURL = url } }

// AuthToken authenticates this call with token instead of ZAMP_AUTH_TOKEN.
func AuthToken(token string) Option { return func(o *options) { o.authToken = token } }

// LogAction shows this call as a log block (true) or does not (false), whatever the run's automatic
// action logs say. Without it the run decides. A call to another deployment or with another token
// than the run's own is never shown.
func LogAction(log bool) Option { return func(o *options) { o.logAction = &log } }

// Execute runs one action and decodes its result into out (a pointer; nil drops the result).
// Numbers in untyped places decode as json.Number.
func Execute(ctx context.Context, actionName string, params any, out any, opts ...Option) error {
	if rv := reflect.ValueOf(out); out != nil && (rv.Kind() != reflect.Pointer || rv.IsNil()) {
		// Refused before the call: found after it, the action would have run for nothing.
		return &HttpClientError{Kind: KindValueError, Message: fmt.Sprintf("out must be a pointer to fill, or nil to drop the result, not %T", out)}
	}
	_, err := execute(ctx, actionName, params, out, opts)
	return err
}

// ExecuteRaw runs one action and returns its result as JSON ("null" when it has none).
func ExecuteRaw(ctx context.Context, actionName string, params any, opts ...Option) (json.RawMessage, error) {
	return execute(ctx, actionName, params, nil, opts)
}

func execute(ctx context.Context, actionName string, params, out any, opts []Option) (json.RawMessage, error) {
	o := options{executionMode: ExecutionModeDurable}
	for _, opt := range opts {
		opt(&o)
	}
	if o.stcSet && o.startToClose <= 0 {
		return nil, &HttpClientError{Kind: KindValueError, Message: "action_start_to_close_timeout must be positive"}
	}
	switch o.executionMode {
	case ExecutionModeSync, ExecutionModeAsync, ExecutionModeDurable, ExecutionModeInline:
	default:
		// A misspelt mode would otherwise run durably without a word (Python refuses it too).
		return nil, &HttpClientError{Kind: KindValueError, Message: fmt.Sprintf("execution_mode must be SYNC, ASYNC, DURABLE or INLINE, not %q", string(o.executionMode))}
	}
	if err := core.CheckHost(ctx); err != nil {
		return nil, err
	}
	paramsJSON, err := pyjson.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("encoding the params of %s: %w", actionName, err)
	}
	if pyjson.IsNull(paramsJSON) {
		paramsJSON = json.RawMessage("{}")
	}
	if !bytes.HasPrefix(paramsJSON, []byte("{")) {
		// Marshal wrote valid JSON, so its first byte says what it is. Python takes a dict and
		// nothing else; the platform's request model does too.
		return nil, &HttpClientError{Kind: KindValueError, Message: fmt.Sprintf("params must be a JSON object (a struct or a map), or nil for none, not %T", params)}
	}
	cfg, err := core.ResolveConfig(ctx, o.baseURL, o.authToken)
	if err != nil {
		return nil, err
	}
	return executeAndShow(ctx, core.Request{
		Action: actionName, Params: paramsJSON, Config: cfg, ChannelContext: zampcontext.ResolveChannelContext(ctx),
		Summary: o.summary, Mode: o.executionMode, Retry: o.retryPolicy, StartToClose: o.startToClose,
	}, out, o.logAction)
}
