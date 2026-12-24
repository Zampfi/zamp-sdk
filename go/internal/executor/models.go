package executor

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/constants"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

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

// DefaultRetryPolicy is the policy of a call that sets none: 3 attempts, 30 s apart, x1.5, at most 15
// min apart.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{InitialInterval: constants.DefaultRetryInitialInterval, MaximumAttempts: constants.DefaultRetryMaximumAttempts,
		MaximumInterval: constants.DefaultRetryMaximumInterval, BackoffCoefficient: constants.DefaultRetryBackoffCoefficient}
}

// MarshalJSON writes the policy as the platform reads it: the intervals are ISO 8601 durations.
func (p RetryPolicy) MarshalJSON() ([]byte, error) {
	return pyjson.Marshal(struct {
		InitialInterval    string       `json:"initial_interval"`
		MaximumAttempts    int          `json:"maximum_attempts"`
		MaximumInterval    string       `json:"maximum_interval"`
		BackoffCoefficient pyjson.Float `json:"backoff_coefficient"`
	}{ISODuration(p.InitialInterval), p.MaximumAttempts, ISODuration(p.MaximumInterval), pyjson.Float(p.BackoffCoefficient)})
}

// ISODuration is d as an ISO 8601 duration ("PT30S", "PT1M30S", "P1DT3S", "PT1.5S", and a year for
// every 365 days: "P1Y168D").
func ISODuration(d time.Duration) string {
	// This is how pydantic writes a timedelta, the years included: both SDKs send the same text.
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

// SdkConfig is where a call goes and with what identity.
type SdkConfig struct {
	BaseUrl   string
	AuthToken string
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
