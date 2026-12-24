// Package executor runs one platform action over the Zamp API, for packages actionexecutor and
// logging: it sends the call, retries it, polls for the result and reads the answer.
package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/constants"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/proc"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

// ResolveConfig is the explicit values, else ZAMP_BASE_URL / ZAMP_AUTH_TOKEN. A missing variable is
// an error of KindKeyError that names it.
func ResolveConfig(ctx context.Context, baseURL, token string) (SdkConfig, error) {
	// The message is the name in quotes, as Python's os.environ[...] raises it.
	getenv := zampcontext.Env(ctx)
	if baseURL == "" {
		if baseURL = getenv(zampcontext.EnvBaseUrl); baseURL == "" {
			return SdkConfig{}, &HttpClientError{Kind: KindKeyError, Message: pyjson.ReprString(zampcontext.EnvBaseUrl), stage: ErrMissingConfig}
		}
	}
	if token == "" {
		if token = getenv(zampcontext.EnvAuthToken); token == "" {
			return SdkConfig{}, &HttpClientError{Kind: KindKeyError, Message: pyjson.ReprString(zampcontext.EnvAuthToken), stage: ErrMissingConfig}
		}
	}
	return SdkConfig{BaseUrl: baseURL, AuthToken: token}, nil
}

// IsAmbientDeployment: cfg targets the deployment ZAMP_BASE_URL names (trailing slashes aside).
// The ambient headers (branch, eval trial, mock case) never follow a call elsewhere. The channel
// context goes in every request body.
func IsAmbientDeployment(ctx context.Context, cfg SdkConfig) bool {
	ambient := strings.TrimRight(zampcontext.Env(ctx)(zampcontext.EnvBaseUrl), "/")
	return ambient != "" && strings.TrimRight(cfg.BaseUrl, "/") == ambient
}

// CheckHost fails unless the process runs on the API host: on the ActionsHub host, the platform's own
// worker, actions dispatch in-process, which this SDK does not do.
func CheckHost(ctx context.Context) error {
	host, err := zampcontext.CurrentExecutionHost(ctx)
	if err != nil {
		return InvalidInput("%w", err)
	}
	if host != zampcontext.ExecutionHostApi {
		return InvalidInput("%s=%s: the Go SDK runs on the API host only; the ActionsHub host is the platform's Python worker", zampcontext.EnvExecutionHost, host)
	}
	return nil
}

// Execute runs one action and returns its result as JSON ("null" when it has none).
func Execute(ctx context.Context, req Request) (json.RawMessage, error) {
	params, err := pyjson.Marshal(req.Params)
	if err != nil {
		return nil, InvalidInput("encoding the params of %s: %w", req.Action, err)
	}
	if pyjson.IsNull(params) {
		params = json.RawMessage("{}")
	}
	retry := DefaultRetryPolicy()
	if req.Retry != nil {
		retry = *req.Retry
	}
	b := body{ActionName: req.Action, Params: params, IsExternalAction: true, RetryPolicy: retry,
		ChannelContext: req.ChannelContext, Summary: req.Summary}
	if req.StartToClose > 0 {
		s := pyjson.Float(seconds(req.StartToClose))
		b.StartToCloseSeconds = &s
	}
	getenv := zampcontext.Env(ctx)
	if chain := getenv(zampcontext.EnvRerunChainId); chain != "" {
		b.RerunChainID = chain
	} else {
		b.RerunChainID = getenv(zampcontext.EnvToolCallId)
	}
	c := &client{baseURL: strings.TrimRight(req.Config.BaseUrl, "/"), header: http.Header{}}
	c.header.Set(constants.HeaderAuthorization, "Bearer "+req.Config.AuthToken)
	if IsAmbientDeployment(ctx, req.Config) {
		for k, v := range ambientRunHeaders(ctx) {
			c.header.Set(k, v)
		}
	}
	if req.Mode == ExecutionModeInline {
		b.ExecutionMode = ExecutionModeInline
		server := constants.InlineServerDefaultTimeout
		if req.StartToClose > 0 {
			server = req.StartToClose
		}
		timeout := time.Duration(math.Ceil((server + constants.InlineResponseGrace).Seconds())) * time.Second
		// Never retried: a failed inline POST may already have run the action.
		data, err := c.do(ctx, http.MethodPost, constants.ActionsRoute, b, timeout)
		if err != nil {
			return nil, stopped(err, "during POST "+constants.ActionsRoute)
		}
		id, err := requiredString(data, "id")
		if err != nil {
			return nil, err
		}
		return resultOrError(data, id, req.Action)
	}
	data, err := c.postWithRetry(ctx, b)
	if err != nil {
		return nil, err
	}
	id, err := requiredString(data, "id")
	if err != nil {
		return nil, err
	}
	limit := constants.PollTimeout
	if req.StartToClose > limit {
		limit = req.StartToClose
	}
	return c.poll(ctx, id, req.Action, limit)
}

// requiredString is data[key] as Python reads it: a missing key is KeyError, any value is used as
// its str().
func requiredString(data map[string]json.RawMessage, key string) (string, error) {
	raw, ok := data[key]
	if !ok {
		return "", &HttpClientError{Kind: KindKeyError, Message: pyjson.ReprString(key), stage: ErrInvalidResponse}
	}
	return pyjson.Str(raw), nil
}

func ambientRunHeaders(ctx context.Context) map[string]string {
	out := map[string]string{}
	branch := zampcontext.CurrentBranchContext(ctx)
	for field, header := range map[string]string{"branch_id": constants.HeaderBranchID, "db_branch_mode": constants.HeaderDBBranchMode, "environment": constants.HeaderEnvironment} {
		if v := branch[field]; v != "" {
			out[header] = v
		}
	}
	if v := zampcontext.CurrentEvalTrialId(ctx); v != "" {
		out[constants.HeaderEvalTrialID] = v
	}
	if v := zampcontext.CurrentMockCaseId(ctx); v != "" {
		out[constants.HeaderMockCaseID] = v
	}
	return out
}

// The waits and the request timeout, replaceable by tests.
var (
	sleepMu   sync.Mutex
	sleepFn   = realSleep
	timeoutFn = func(d time.Duration) time.Duration { return d }
)

func realSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// SetSleep replaces the wait between retries and polls (tests); it returns the restore func.
func SetSleep(f func(context.Context, time.Duration) error) func() {
	sleepMu.Lock()
	defer sleepMu.Unlock()
	prev := sleepFn
	sleepFn = f
	return func() { sleepMu.Lock(); sleepFn = prev; sleepMu.Unlock() }
}

func sleep(ctx context.Context, d time.Duration) error {
	sleepMu.Lock()
	f := sleepFn
	sleepMu.Unlock()
	return f(ctx, d)
}

// SetRequestTimeout replaces the time one request may take (tests): f gets the SDK's timeout and
// returns the one to use. It returns the restore func.
func SetRequestTimeout(f func(time.Duration) time.Duration) func() {
	sleepMu.Lock()
	defer sleepMu.Unlock()
	prev := timeoutFn
	timeoutFn = f
	return func() { sleepMu.Lock(); timeoutFn = prev; sleepMu.Unlock() }
}

func requestTimeout(d time.Duration) time.Duration {
	sleepMu.Lock()
	f := timeoutFn
	sleepMu.Unlock()
	return f(d)
}

func (c *client) postWithRetry(ctx context.Context, b body) (map[string]json.RawMessage, error) {
	interval, elapsed := constants.PostRetryInitialInterval, time.Duration(0)
	for {
		data, err := c.do(ctx, http.MethodPost, constants.ActionsRoute, b, constants.DefaultRequestTimeout)
		if err == nil {
			return data, nil
		}
		var pe *HttpClientError
		if !errors.As(err, &pe) || pe.StatusCode < 500 || elapsed >= constants.PostRetryTimeout {
			return nil, stopped(err, "during POST "+constants.ActionsRoute)
		}
		if serr := sleep(ctx, interval); serr != nil {
			return nil, fmt.Errorf("stopped while retrying POST %s after %q: %w", constants.ActionsRoute, err.Error(), serr)
		}
		elapsed += interval
		interval = min(time.Duration(float64(interval)*constants.PostRetryBackoffCoefficient), constants.PostRetryMaxInterval)
	}
}

func (c *client) poll(ctx context.Context, id, action string, limit time.Duration) (json.RawMessage, error) {
	interval, elapsed := constants.PollInitialInterval, time.Duration(0)
	for elapsed < limit {
		if err := sleep(ctx, interval); err != nil {
			// The action goes on at the platform: the id is what the caller needs to find it.
			return nil, fmt.Errorf("stopped while waiting for action %s: %w", id, err)
		}
		elapsed += interval
		data, err := c.do(ctx, http.MethodGet, constants.ActionsRoute+"/"+id, nil, constants.DefaultRequestTimeout)
		if err != nil {
			var pe *HttpClientError
			if errors.As(err, &pe) {
				if pe.StatusCode >= 500 {
					interval = min(time.Duration(float64(interval)*constants.PollBackoffCoefficient), constants.PollMaxInterval)
					continue
				}
				pe.ActionId = id // the action exists and may still be running: only the poll failed
			}
			return nil, stopped(err, "while waiting for action "+id)
		}
		// Anything but a status of RUNNING ends the wait, a missing status included.
		if ActionStatus(pyjson.Str(data["status"])) != ActionStatusRunning {
			return resultOrError(data, id, action)
		}
		interval = min(time.Duration(float64(interval)*constants.PollBackoffCoefficient), constants.PollMaxInterval)
	}
	return nil, &HttpClientError{Kind: KindTimeoutError, ActionId: id, stage: ErrActionTimeout,
		Message: fmt.Sprintf("Action %s did not complete within %ss", id, pyjson.FloatRepr(seconds(limit)))}
}

// resultOrError reads the end of an action: its result, or the error that its status stands for.
func resultOrError(data map[string]json.RawMessage, id, action string) (json.RawMessage, error) {
	text, err := requiredString(data, "status")
	if err != nil {
		var pe *HttpClientError
		if errors.As(err, &pe) {
			pe.ActionId = id // the action exists: only its answer cannot be used
		}
		return nil, err
	}
	// A status that is not a JSON string reads as Python's str() of it ("5", "None", "['x']"),
	// which is none of the statuses below.
	status := ActionStatus(text)
	switch status {
	case ActionStatusCompleted:
		if raw, ok := data["result"]; ok {
			return raw, nil
		}
		return json.RawMessage("null"), nil
	case ActionStatusApprovalRequired:
		policy, ok := data["policy_result_id"]
		if !ok || !pyjson.Truthy(policy) {
			return nil, &HttpClientError{Kind: KindRuntimeError, ActionId: id, ActionStatus: status, stage: ErrInvalidResponse,
				Message: fmt.Sprintf("Action %s APPROVAL_REQUIRED without a policy_result_id", id)}
		}
		return nil, &ApprovalRequiredError{ActionID: id, ActionName: action, PolicyResultID: policy}
	case ActionStatusFailed, ActionStatusCanceled, ActionStatusTerminated, ActionStatusTimedOut:
		text = "unknown error"
		if _, ok := data["error"]; ok {
			text = "no reason given" // it is null: any other error has ended the call in do
		}
		return nil, &HttpClientError{Kind: KindRuntimeError, ActionId: id, ActionStatus: status, stage: ErrActionFailed,
			Message: fmt.Sprintf("Action %s %s: %s", id, status, text)}
	}
	return nil, &HttpClientError{Kind: KindRuntimeError, ActionId: id, ActionStatus: status, stage: ErrInvalidResponse,
		Message: fmt.Sprintf("Action %s unexpected status: %s", id, text)}
}

// seconds is d as Python's timedelta.total_seconds() gives it: whole microseconds over a million
// in one division, so 1118 ms is 1.118 and not 1.1179999999999999.
func seconds(d time.Duration) float64 { return float64(d.Microseconds()) / 1e6 }

// stopped says what was going on when the caller's own cancellation or deadline ended a call. A
// failed call (an *HttpClientError) passes through as it is.
func stopped(err error, doing string) error {
	var pe *HttpClientError
	if errors.As(err, &pe) {
		return err
	}
	return fmt.Errorf("stopped %s: %w", doing, err)
}

// HaltForApproval stops the process: the marker line on stdout, then exit 43. The platform runs
// the code again from the top once a person approves the call. beforeExit runs between the two, for
// the caller to close the call's log block.
func HaltForApproval(e *ApprovalRequiredError, beforeExit func()) {
	proc.Println(e.MarkerLine())
	beforeExit()
	proc.Exit(constants.ToolApprovalExitCode)
}
