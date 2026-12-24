package constants

import "time"

const (
	ActionsRoute        = "/actions"
	HeaderAuthorization = "Authorization"
	HeaderBranchID      = "X-BRANCH-ID"
	HeaderDBBranchMode  = "X-DB-BRANCH-MODE"
	HeaderEnvironment   = "X-ENVIRONMENT"
	HeaderEvalTrialID   = "X-EVAL-TRIAL-ID"
	HeaderMockCaseID    = "X-MOCK-CASE-ID"

	// DefaultRequestTimeout is the time one request may take. An INLINE one gets the time the
	// platform gives the action and a grace, so that the platform's answer comes first.
	DefaultRequestTimeout      = 30 * time.Second
	InlineServerDefaultTimeout = 60 * time.Second
	InlineResponseGrace        = 10 * time.Second
)
