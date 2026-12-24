package constants

import "time"

const (
	// Poll: the waits between two looks at a durable action, and how long the SDK keeps looking.
	PollInitialInterval    = 100 * time.Millisecond
	PollBackoffCoefficient = 1.5
	PollMaxInterval        = 30 * time.Second
	PollTimeout            = time.Hour

	// PostRetry: the waits before a POST that got a 5xx is sent again, and for how long.
	PostRetryInitialInterval    = time.Second
	PostRetryBackoffCoefficient = 2.0
	PostRetryMaxInterval        = 30 * time.Second
	PostRetryTimeout            = time.Hour

	// DefaultRetry: the policy sent with a call, by which the platform retries the action.
	DefaultRetryInitialInterval    = 30 * time.Second
	DefaultRetryMaximumAttempts    = 3
	DefaultRetryMaximumInterval    = 15 * time.Minute
	DefaultRetryBackoffCoefficient = 1.5
)
