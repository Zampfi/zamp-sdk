package datasets

import (
	"context"
	"errors"
	"fmt"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
)

// Result is one statement's outcome in a transaction.
type Result struct {
	Rows     []Row `json:"rows"`
	RowCount int64 `json:"row_count"`
}

// Tx buffers statements and ships them as one transaction, once: every Add lands together or not at
// all. It is not for use by several goroutines at the same time.
type Tx struct {
	opts       options
	statements []wireStmt
	err        error // a misuse seen by Transaction or Add; Commit returns it and sends nothing
	sent       bool  // the statements went out, or may have
	// Results answer the statements in Add order, after Commit.
	Results []Result
}

// Transaction starts a buffered transaction: Add its statements, then Commit them. An ExpectedRows
// guard belongs to one statement: give it to Add. Given here it would guard nothing, so Commit
// refuses the transaction.
func Transaction(opts ...Option) *Tx {
	tx := &Tx{opts: apply(opts)}
	if tx.opts.expectedRows != nil {
		tx.err = &AgentDbError{Message: "transaction() takes no expected_rows: pass ExpectedRows to Add, for the statement it guards", StatementIndex: -1}
	}
	return tx
}

// Add buffers one statement and returns its index in Results. Nothing runs until Commit. It reads
// the ExpectedRows option; the others belong to Transaction. A statement that cannot be built, or
// an argument that cannot be sent, makes Commit fail and send nothing. So does an Add after the
// transaction was sent: Commit then returns ErrTxDone.
func (tx *Tx) Add(st Statement, opts ...Option) int {
	ws, err := toWireStmt(st, apply(opts).expectedRows)
	if err != nil && tx.err == nil {
		tx.err = err
	}
	tx.statements = append(tx.statements, ws)
	return len(tx.statements) - 1
}

// Commit sends the buffered statements as one transaction; with none it sends nothing. Do not
// call it when the code that built the transaction failed: a half-built body would commit an
// intent nobody stated.
//
// A transaction is for one Commit. After one that sent it, whatever the answer was and also when none
// came, another sends nothing and returns ErrTxDone. When no answer came (a timeout, a lost
// connection, the end of ctx) the statements may have been committed: look before you put them in a
// new transaction.
func (tx *Tx) Commit(ctx context.Context) error {
	if tx.sent {
		return &AgentDbError{Message: ErrTxDone.Error(), StatementIndex: -1, Err: ErrTxDone}
	}
	if tx.err != nil {
		return tx.err
	}
	if len(tx.statements) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		// The context had ended before the call: nothing goes out, and the transaction can still be sent.
		return fmt.Errorf("stopped before sending the transaction: %w", err)
	}
	tx.sent = true
	raw, err := call(ctx, ActionExecuteSql, executeParams{Statements: tx.statements, MaxResultRows: tx.opts.maxResultRows}, tx.opts.executionMode)
	if err != nil {
		// These two alone say that nothing went out.
		tx.sent = !errors.Is(err, actionexecutor.ErrValidation) && !errors.Is(err, actionexecutor.ErrMissingConfig)
		return err
	}
	var resp struct {
		Results []Result `json:"results"`
	}
	if err := pyjson.Unmarshal(raw, &resp); err != nil {
		return &AgentDbError{Message: "agent_db_execute_sql returned an unreadable result: " + err.Error(), StatementIndex: -1}
	}
	if len(resp.Results) != len(tx.statements) {
		// The statements have run. Callers index Results with what Add returned, so a short list
		// would panic there.
		return &AgentDbError{Message: fmt.Sprintf("agent_db_execute_sql answered %d results for %d statements", len(resp.Results), len(tx.statements)), StatementIndex: -1}
	}
	tx.Results = resp.Results
	for i := range tx.Results {
		if tx.Results[i].Rows == nil {
			tx.Results[i].Rows = []Row{}
		}
	}
	return nil
}
