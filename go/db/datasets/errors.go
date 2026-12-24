package datasets

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
)

// ErrTxDone is what Commit returns, in an *AgentDbError, for a transaction that was already sent.
var ErrTxDone = errors.New("the transaction was already sent: start a new one with Transaction")

// AgentDbError is a failed database operation (the Python SDK's AgentDbError).
//
// Sqlstate and StatementIndex are set when the platform reported them, the common case for a SQL
// failure. They are empty / -1 for failures that never reached Postgres (an authorization refusal,
// a gate rejection, a transport error), so "no SQLSTATE" is meaningful, not just missing data.
type AgentDbError struct {
	Message        string
	Sqlstate       string
	StatementIndex int // -1 when the platform named no statement
	ActionId       string
	ActionStatus   actionexecutor.ActionStatus
	Err            error // the platform call's error (a *actionexecutor.HttpClientError), when there was one, or ErrTxDone
}

// Error reads like the Python SDK's: "<message> [sqlstate=XXXXX] [statement N]".
func (e *AgentDbError) Error() string {
	var b strings.Builder
	b.WriteString(e.Message)
	if e.Sqlstate != "" {
		b.WriteString(" [sqlstate=")
		b.WriteString(e.Sqlstate)
		b.WriteString("]")
	}
	if e.StatementIndex >= 0 {
		b.WriteString(" [statement ")
		b.WriteString(strconv.Itoa(e.StatementIndex))
		b.WriteString("]")
	}
	return b.String()
}

// Unwrap gives the platform call's error (e.g. an *actionexecutor.HttpClientError with the HTTP
// status of a 429), so errors.Is tells at which stage the call failed (actionexecutor.ErrRequestFailed).
func (e *AgentDbError) Unwrap() error { return e.Err }

// Cross-repo contract with the platform, which writes
//
//	"statement 3 failed [sqlstate=23505]: ..."                (per statement)
//	"agent_db_create_dataset failed [sqlstate=42501]: ..."    (per action)
//
// and the executor's "Action <id> <status>: <error>" wrapper. Tokens match independently and
// tolerantly (the Python SDK's regexes), so a changed shape degrades to a plain message.
var (
	sqlstateRE   = regexp.MustCompile(`(?i)sqlstate[=:]\s*([0-9A-Za-z]{5})\b`)
	stmtIndexRE  = regexp.MustCompile(`(?i)statement[\s_](?:index[=:]\s*)?(\d+)`)
	actionTextRE = regexp.MustCompile(`(?s)^Action\s+(\S+)\s+(\S+?):\s*(.*)`)
)

// parseError builds an *AgentDbError from a platform failure text.
func parseError(text string, cause error) *AgentDbError {
	e := &AgentDbError{Message: text, StatementIndex: -1, Err: cause}
	if m := actionTextRE.FindStringSubmatch(text); m != nil {
		e.ActionId, e.ActionStatus, e.Message = m[1], actionexecutor.ActionStatus(m[2]), m[3]
	}
	e.Message = strings.TrimSpace(e.Message)
	if m := sqlstateRE.FindStringSubmatch(text); m != nil {
		e.Sqlstate = m[1]
	}
	if m := stmtIndexRE.FindStringSubmatch(text); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			e.StatementIndex = n
		}
	}
	return e
}
