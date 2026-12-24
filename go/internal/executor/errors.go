package executor

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/constants"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
)

// The kinds of an HttpClientError. Package actionexecutor says what each one stands for.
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

// HttpClientError is a failed platform call: Message is its text, and Kind says what failed.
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

// ApprovalRequiredError: the platform refused the call until a person approves it. The process halts
// on it (HaltForApproval).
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
	return constants.ToolApprovalMarker + " " + payload
}
