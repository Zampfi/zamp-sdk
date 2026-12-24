// Package core runs one platform action over the Zamp API: the Python SDK's
// ActionExecutor._execute_action, behind packages actionexecutor and logging.
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/proc"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

// Wire constants (spec/wire.yaml).
const (
	ActionsRoute                   = "/actions"
	HeaderAuthorization            = "Authorization"
	HeaderBranchID                 = "X-BRANCH-ID"
	HeaderDBBranchMode             = "X-DB-BRANCH-MODE"
	HeaderEnvironment              = "X-ENVIRONMENT"
	HeaderEvalTrialID              = "X-EVAL-TRIAL-ID"
	HeaderMockCaseID               = "X-MOCK-CASE-ID"
	DefaultRequestTimeout          = 30 * time.Second
	InlineServerDefaultTimeout     = 60 * time.Second
	InlineResponseGrace            = 10 * time.Second
	PollInitialInterval            = 100 * time.Millisecond
	PollBackoffCoefficient         = 1.5
	PollMaxInterval                = 30 * time.Second
	PollTimeout                    = time.Hour
	PostRetryInitialInterval       = time.Second
	PostRetryBackoffCoefficient    = 2.0
	PostRetryMaxInterval           = 30 * time.Second
	PostRetryTimeout               = time.Hour
	ToolApprovalMarker             = "__ZAMP_SDK_TOOL_APPROVAL__"
	ToolApprovalExitCode           = 43
	DefaultRetryInitialInterval    = 30 * time.Second
	DefaultRetryMaximumAttempts    = 3
	DefaultRetryMaximumInterval    = 15 * time.Minute
	DefaultRetryBackoffCoefficient = 1.5
)

// maxResponseBytes is the largest answer read (64 MiB): a larger one is refused, so that one
// runaway result cannot take the process's memory. Python reads any size.
var maxResponseBytes int64 = 64 << 20

// ActionStatus is where an action stands, as the platform reports it.
type ActionStatus string

const (
	ActionStatusRunning          ActionStatus = "RUNNING"
	ActionStatusCompleted        ActionStatus = "COMPLETED"
	ActionStatusFailed           ActionStatus = "FAILED"
	ActionStatusCanceled         ActionStatus = "CANCELED"
	ActionStatusTerminated       ActionStatus = "TERMINATED"
	ActionStatusTimedOut         ActionStatus = "TIMED_OUT"
	ActionStatusApprovalRequired ActionStatus = "APPROVAL_REQUIRED"
)

// ExecutionMode is how the platform runs an action.
type ExecutionMode string

const (
	ExecutionModeSync    ExecutionMode = "SYNC"
	ExecutionModeAsync   ExecutionMode = "ASYNC"
	ExecutionModeDurable ExecutionMode = "DURABLE"
	ExecutionModeInline  ExecutionMode = "INLINE"
)

// RetryPolicy is the Temporal retry policy sent with every call.
type RetryPolicy struct {
	InitialInterval    time.Duration
	MaximumAttempts    int
	MaximumInterval    time.Duration
	BackoffCoefficient float64
}

// DefaultRetryPolicy is RetryPolicy.default(): 3 attempts, 30 s, x1.5, at most 15 min apart.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{InitialInterval: DefaultRetryInitialInterval, MaximumAttempts: DefaultRetryMaximumAttempts,
		MaximumInterval: DefaultRetryMaximumInterval, BackoffCoefficient: DefaultRetryBackoffCoefficient}
}

// MarshalJSON writes what pydantic's model_dump(mode="json") writes: ISO 8601 durations.
func (p RetryPolicy) MarshalJSON() ([]byte, error) {
	return pyjson.Marshal(struct {
		InitialInterval    string       `json:"initial_interval"`
		MaximumAttempts    int          `json:"maximum_attempts"`
		MaximumInterval    string       `json:"maximum_interval"`
		BackoffCoefficient pyjson.Float `json:"backoff_coefficient"`
	}{ISODuration(p.InitialInterval), p.MaximumAttempts, ISODuration(p.MaximumInterval), pyjson.Float(p.BackoffCoefficient)})
}

// ISODuration is pydantic's timedelta serialisation ("PT30S", "PT1M30S", "P1DT3S", "PT1.5S",
// and a year for every 365 days: "P1Y168D").
func ISODuration(d time.Duration) string {
	sign := ""
	if d < 0 {
		sign, d = "-", -d
	}
	days := int64(d / (24 * time.Hour))
	d -= time.Duration(days) * 24 * time.Hour
	h, m := int64(d/time.Hour), int64((d%time.Hour)/time.Minute)
	s := float64(d%time.Minute) / float64(time.Second)
	var b strings.Builder
	b.WriteString(sign + "P")
	if days >= 365 {
		fmt.Fprintf(&b, "%dY", days/365)
	}
	if days%365 > 0 {
		fmt.Fprintf(&b, "%dD", days%365)
	}
	if h > 0 || m > 0 || s > 0 || days == 0 {
		b.WriteString("T")
		if h > 0 {
			fmt.Fprintf(&b, "%dH", h)
		}
		if m > 0 {
			fmt.Fprintf(&b, "%dM", m)
		}
		if s > 0 || (h == 0 && m == 0) {
			b.WriteString(strconv.FormatFloat(s, 'f', -1, 64) + "S")
		}
	}
	return b.String()
}

// Error kinds: the Python SDK's exception classes, so a message reads the same in both.
const (
	KindHttpClientError = "HttpClientError"
	KindRuntimeError    = "RuntimeError"
	KindTimeoutError    = "TimeoutError"
	KindKeyError        = "KeyError"
	KindValueError      = "ValueError"
)

// The stages at which a call fails. Every HttpClientError made here matches one of them with
// errors.Is.
var (
	ErrValidation      = errors.New("the call was refused before sending: invalid input")
	ErrMissingConfig   = errors.New("the call was refused before sending: no base URL or token")
	ErrRequestFailed   = errors.New("the HTTP request failed")
	ErrInvalidResponse = errors.New("the platform's answer cannot be used")
	ErrActionFailed    = errors.New("the action ended in failure")
	ErrActionTimeout   = errors.New("the action is still running and the SDK stopped waiting")
)

// HttpClientError is a failed platform call; Message is the text the Python SDK raises with, and
// Kind the exception class it raises: Go has one error type for all of them.
type HttpClientError struct {
	Kind         string
	Message      string
	StatusCode   int    // HTTP status; 0 without a response
	ResponseBody string // the response body of an HTTP error
	ActionId     string
	ActionStatus ActionStatus // the action's terminal status
	Err          error

	stage error // one of ErrValidation ... ErrActionTimeout, set where the error is made
}

func (e *HttpClientError) Error() string { return e.Message }
func (e *HttpClientError) Unwrap() error { return e.Err }

// Is makes errors.Is(err, ErrValidation) and the like true for the stage the call failed at.
func (e *HttpClientError) Is(target error) bool { return target == e.stage }

// InvalidInput is the error of a call that is refused before anything is sent. It takes what
// fmt.Errorf takes.
func InvalidInput(format string, args ...any) *HttpClientError {
	err := fmt.Errorf(format, args...)
	return &HttpClientError{Kind: KindValueError, Message: err.Error(), Err: errors.Unwrap(err), stage: ErrValidation}
}

// ApprovalRequiredError: the platform refused the call until a person approves it. Package
// actionexecutor halts the process on it (marker line, exit 43), as the Python SDK does.
type ApprovalRequiredError struct {
	ActionID       string
	ActionName     string
	PolicyResultID json.RawMessage
}

func (e *ApprovalRequiredError) Error() string {
	return fmt.Sprintf("Action %s (%s) needs approval", e.ActionID, e.ActionName)
}

// MarkerLine is the stdout line the platform reads to learn which approval the halted run waits on.
func (e *ApprovalRequiredError) MarkerLine() string {
	payload, _ := pyjson.Reformat([]byte(fmt.Sprintf(`{"policy_result_id":%s,"action_name":%s}`,
		e.PolicyResultID, pyjson.Quote(e.ActionName))))
	return ToolApprovalMarker + " " + payload
}

// SdkConfig is where a call goes and with what identity.
type SdkConfig struct {
	BaseUrl   string
	AuthToken string
}

// ResolveConfig is the explicit values, else ZAMP_BASE_URL / ZAMP_AUTH_TOKEN. A missing variable
// is a KeyError naming it, as Python's os.environ[...] raises.
func ResolveConfig(ctx context.Context, baseURL, token string) (SdkConfig, error) {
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
// context goes in every request body, as in Python.
func IsAmbientDeployment(ctx context.Context, cfg SdkConfig) bool {
	ambient := strings.TrimRight(zampcontext.Env(ctx)(zampcontext.EnvBaseUrl), "/")
	return ambient != "" && strings.TrimRight(cfg.BaseUrl, "/") == ambient
}

// CheckHost fails unless the process runs on the API host: the ActionsHub host is the platform's
// Python worker, where actions dispatch in-process.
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

// Request is one action call.
type Request struct {
	Action         string
	Params         any
	Config         SdkConfig
	ChannelContext *zampcontext.ChannelContext
	Summary        *string
	Mode           ExecutionMode
	Retry          *RetryPolicy
	StartToClose   time.Duration // 0: the platform default
}

type body struct {
	ActionName          string                      `json:"action_name"`
	Params              json.RawMessage             `json:"params"`
	IsExternalAction    bool                        `json:"is_external_action"`
	RetryPolicy         RetryPolicy                 `json:"retry_policy"`
	ChannelContext      *zampcontext.ChannelContext `json:"channel_context,omitempty"`
	Summary             *string                     `json:"summary,omitempty"`
	StartToCloseSeconds *pyjson.Float               `json:"start_to_close_timeout_seconds,omitempty"`
	RerunChainID        string                      `json:"rerun_chain_id,omitempty"`
	ExecutionMode       ExecutionMode               `json:"execution_mode,omitempty"`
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
	c.header.Set(HeaderAuthorization, "Bearer "+req.Config.AuthToken)
	if IsAmbientDeployment(ctx, req.Config) {
		for k, v := range ambientRunHeaders(ctx) {
			c.header.Set(k, v)
		}
	}
	if req.Mode == ExecutionModeInline {
		b.ExecutionMode = ExecutionModeInline
		server := InlineServerDefaultTimeout
		if req.StartToClose > 0 {
			server = req.StartToClose
		}
		timeout := time.Duration(math.Ceil((server + InlineResponseGrace).Seconds())) * time.Second
		// Never retried: a failed inline POST may already have run the action.
		data, err := c.do(ctx, http.MethodPost, ActionsRoute, b, timeout)
		if err != nil {
			return nil, stopped(err, "during POST "+ActionsRoute)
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
	limit := PollTimeout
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
	for field, header := range map[string]string{"branch_id": HeaderBranchID, "db_branch_mode": HeaderDBBranchMode, "environment": HeaderEnvironment} {
		if v := branch[field]; v != "" {
			out[header] = v
		}
	}
	if v := zampcontext.CurrentEvalTrialId(ctx); v != "" {
		out[HeaderEvalTrialID] = v
	}
	if v := zampcontext.CurrentMockCaseId(ctx); v != "" {
		out[HeaderMockCaseID] = v
	}
	return out
}

// ── HTTP ──────────────────────────────────────────────────────────────────────────────────────

// httpClient is shared by every call. No proxy from the environment: the Python SDK's aiohttp
// session does not read one either.
var httpClient = &http.Client{CheckRedirect: checkRedirect, Transport: &http.Transport{
	DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	ForceAttemptHTTP2:   true,
	MaxIdleConnsPerHost: 8,
	// A kept connection is used again only within a second. Servers and proxies keep an idle
	// connection for several seconds at the least, so a request never goes out on one that the
	// other side has just closed: it would fail with no way to tell whether it ran, and a POST
	// cannot be sent twice. Python opens a connection per request.
	IdleConnTimeout:     time.Second,
	TLSHandshakeTimeout: 10 * time.Second,
}}

// The waits and the request timeout, replaceable by tests.
var (
	sleepMu   sync.Mutex
	sleepFn   = realSleep
	timeoutFn = func(d time.Duration) time.Duration { return d }
)

// checkRedirect follows a redirect as net/http does (at most 10), but the token goes only to the
// origin it was sent to: another scheme, host or port gets the request without it, as in the
// Python SDK's HTTP client. net/http alone would send it on to another port or a subdomain.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if first := via[0].URL; req.URL.Scheme != first.Scheme || req.URL.Host != first.Host {
		req.Header.Del(HeaderAuthorization)
	}
	return nil
}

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

type client struct {
	baseURL string
	header  http.Header
}

// do is the Python HttpClient._request: a non-2xx status, or a 2xx body whose "error" is not
// null, is an HttpClientError; a body with "data" (and no error) reads as {"payload": data}.
func (c *client) do(ctx context.Context, method, route string, payload any, timeout time.Duration) (map[string]json.RawMessage, error) {
	url := c.baseURL + "/" + strings.TrimLeft(route, "/")
	var reader io.Reader
	if payload != nil {
		text, err := pyjson.Dumps(payload)
		if err != nil {
			return nil, &HttpClientError{Kind: KindHttpClientError, Message: "Unexpected error: " + err.Error(), Err: err, stage: ErrValidation}
		}
		reader = strings.NewReader(text)
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(caller, requestTimeout(timeout))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		stage := ErrValidation // the base URL is at fault, and nothing was sent
		if method == http.MethodGet {
			stage = ErrInvalidResponse // the POST went to that base URL: it is the id the platform gave
		}
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: "Unexpected error: " + err.Error(), Err: err, stage: stage}
	}
	req.Header = c.header.Clone()
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	status, data, err := send(req)
	switch {
	case err == nil:
	case caller.Err() != nil:
		return nil, caller.Err() // the caller stopped the call: its own error, not a failed call
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
		// aiohttp raises a bare TimeoutError, whose text is empty.
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: "Request timed out: ", Err: err, stage: ErrRequestFailed}
	default:
		// No status: an answer that could not be read is a network error and is not retried,
		// whatever its status line said (Python's client never sees that status).
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: "Network error: " + err.Error(), Err: err, stage: ErrRequestFailed}
	}
	if int64(len(data)) > maxResponseBytes {
		return nil, &HttpClientError{Kind: KindHttpClientError, StatusCode: status, stage: ErrInvalidResponse,
			Message: fmt.Sprintf("the answer of %s %s is larger than %d MiB, the most the Go SDK reads: ask for less in one call", method, url, maxResponseBytes>>20)}
	}
	if status < 200 || status >= 400 {
		msg := fmt.Sprintf("HTTP %d from %s", status, url)
		var top map[string]json.RawMessage
		if json.Unmarshal(data, &top) == nil {
			var m string
			if json.Unmarshal(top["message"], &m) == nil && strings.TrimSpace(m) != "" {
				msg += ": " + strings.TrimSpace(m)
			}
		}
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: msg, StatusCode: status, ResponseBody: string(data), stage: ErrRequestFailed}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: "Unexpected error: " + err.Error(), StatusCode: status, ResponseBody: string(data), Err: err, stage: ErrInvalidResponse}
	}
	if raw, ok := top["error"]; ok && !pyjson.IsNull(raw) {
		return nil, &HttpClientError{Kind: KindHttpClientError, Message: errorText(raw), StatusCode: status, ResponseBody: string(data), stage: ErrActionFailed}
	}
	if raw, ok := top["data"]; ok {
		return map[string]json.RawMessage{"payload": raw}, nil
	}
	return top, nil
}

// send makes the request and reads the whole answer, up to one byte past the most the SDK takes.
func send(req *http.Request) (status int, data []byte, err error) {
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	return resp.StatusCode, data, err
}

// errorText is the Python client's reading of a non-null "error": an object's "message" (as
// str() of whatever it holds), else str() of the value itself.
func errorText(raw json.RawMessage) string {
	if m, ok := pyjson.Object(raw)["message"]; ok {
		return pyjson.Str(m)
	}
	return pyjson.Str(raw)
}

func (c *client) postWithRetry(ctx context.Context, b body) (map[string]json.RawMessage, error) {
	interval, elapsed := PostRetryInitialInterval, time.Duration(0)
	for {
		data, err := c.do(ctx, http.MethodPost, ActionsRoute, b, DefaultRequestTimeout)
		if err == nil {
			return data, nil
		}
		var pe *HttpClientError
		if !errors.As(err, &pe) || pe.StatusCode < 500 || elapsed >= PostRetryTimeout {
			return nil, stopped(err, "during POST "+ActionsRoute)
		}
		if serr := sleep(ctx, interval); serr != nil {
			return nil, fmt.Errorf("stopped while retrying POST %s after %q: %w", ActionsRoute, err.Error(), serr)
		}
		elapsed += interval
		interval = min(time.Duration(float64(interval)*PostRetryBackoffCoefficient), PostRetryMaxInterval)
	}
}

func (c *client) poll(ctx context.Context, id, action string, limit time.Duration) (json.RawMessage, error) {
	interval, elapsed := PollInitialInterval, time.Duration(0)
	for elapsed < limit {
		if err := sleep(ctx, interval); err != nil {
			// The action goes on at the platform: the id is what the caller needs to find it.
			return nil, fmt.Errorf("stopped while waiting for action %s: %w", id, err)
		}
		elapsed += interval
		data, err := c.do(ctx, http.MethodGet, ActionsRoute+"/"+id, nil, DefaultRequestTimeout)
		if err != nil {
			var pe *HttpClientError
			if errors.As(err, &pe) {
				if pe.StatusCode >= 500 {
					interval = min(time.Duration(float64(interval)*PollBackoffCoefficient), PollMaxInterval)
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
		interval = min(time.Duration(float64(interval)*PollBackoffCoefficient), PollMaxInterval)
	}
	return nil, &HttpClientError{Kind: KindTimeoutError, ActionId: id, stage: ErrActionTimeout,
		Message: fmt.Sprintf("Action %s did not complete within %ss", id, pyjson.FloatRepr(seconds(limit)))}
}

// resultOrError is the Python SDK's _result_or_raise.
func resultOrError(data map[string]json.RawMessage, id, action string) (json.RawMessage, error) {
	text, err := requiredString(data, "status")
	if err != nil {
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
// the code again from the top once a person approves the call. beforeExit runs between the two,
// where the Python SDK closes the call's log block.
func HaltForApproval(e *ApprovalRequiredError, beforeExit func()) {
	proc.Println(e.MarkerLine())
	beforeExit()
	proc.Exit(ToolApprovalExitCode)
}
