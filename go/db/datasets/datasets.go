// Package datasets is the agent-managed database (datasets): the Go counterpart of the Python SDK's
// zamp_sdk.db.datasets. One platform round trip per Execute, per Transaction commit (one Postgres
// transaction), per Table / Tables, per Stream page.
//
//	rows, err := datasets.Execute(ctx, sq.Select("id", "amount").From("invoices").Where(sq.Eq{"status": "open"}))
//
// The Python SDK takes SQLAlchemy statements; this package takes squirrel statements
// (github.com/Masterminds/squirrel, imported as sq above), and S for SQL text with positional
// $1..$n arguments where squirrel has no builder for the statement. Everything else is the same
// wire:
// {"statements": [{"sql", "args"?, "expected_rows"?}], "max_result_rows"?} to agent_db_execute_sql,
// INLINE unless the call says otherwise, and every failure an *AgentDbError. Two things are not
// failures of the database call and come back as they are: the caller's own cancellation or
// deadline (errors.Is context.Canceled / context.DeadlineExceeded), and a DURABLE call still
// running when the poll window ends (errors.Is actionexecutor.ErrActionTimeout).
package datasets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	sq "github.com/Masterminds/squirrel"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
)

// Platform actions this package calls, and its defaults.
const (
	ActionExecuteSql      = "agent_db_execute_sql"
	ActionDescribeDataset = "agent_db_describe_dataset"
	ActionCreateDataset   = "agent_db_create_dataset"
	ActionDropDataset     = "agent_db_drop_dataset"
	// DefaultPageSize matches the platform's max_result_rows default, so a full page is the
	// most one call returns.
	DefaultPageSize = 10000
	// IdColumn is the primary key the platform injects into every dataset.
	IdColumn = "id"
)

// Row is one result row, column name to value (numbers as json.Number).
type Row = map[string]any

// Statement is what Execute, Tx.Add and Stream run: a squirrel statement, or SQL text from S. It
// is the Go counterpart of the SQLAlchemy statement the Python SDK takes. A squirrel statement is
// written with squirrel's own "?" and is sent with Postgres placeholders ($1, $2): see render.
type Statement interface {
	ToSql() (string, []any, error)
}

// Stmt is a statement as SQL text with its positional arguments ($1 = Args[0]), for what squirrel
// has no builder for.
type Stmt struct {
	SQL  string
	Args []any
}

// S is a Stmt.
func S(sql string, args ...any) Stmt { return Stmt{SQL: sql, Args: args} }

// ToSql makes a Stmt a Statement: its text and arguments as they are.
func (st Stmt) ToSql() (string, []any, error) { return st.SQL, st.Args, nil }

var squirrelPackage = reflect.TypeOf(sq.Eq{}).PkgPath()

// render gives a statement's SQL text and arguments. A squirrel statement gets Postgres
// placeholders here, on the outermost statement, so the numbers stay right with subqueries inside
// (squirrel's default "?" is not Postgres). Anything else is taken as it is.
func render(st Statement) (Stmt, error) {
	// A pointer to a statement is the statement (&q for a squirrel q), and a nil one is none.
	if rv := reflect.ValueOf(st); rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			st = nil
		} else if pointee, ok := rv.Elem().Interface().(Statement); ok {
			st = pointee
		}
	}
	isExpression := false // a squirrel value that takes no placeholder setting, such as sq.Expr
	switch q := st.(type) {
	case nil:
		return Stmt{}, &AgentDbError{Message: "no statement was given", StatementIndex: -1}
	case sq.SelectBuilder:
		st = q.PlaceholderFormat(sq.Dollar)
	case sq.InsertBuilder:
		st = q.PlaceholderFormat(sq.Dollar)
	case sq.UpdateBuilder:
		st = q.PlaceholderFormat(sq.Dollar)
	case sq.DeleteBuilder:
		st = q.PlaceholderFormat(sq.Dollar)
	default:
		isExpression = reflect.TypeOf(st).PkgPath() == squirrelPackage
	}
	sql, args, err := st.ToSql()
	if err == nil && isExpression {
		sql, err = sq.Dollar.ReplacePlaceholders(sql)
	}
	if err != nil {
		return Stmt{}, &AgentDbError{Message: "the statement could not be built: " + err.Error(), StatementIndex: -1, Err: err}
	}
	return Stmt{SQL: sql, Args: args}, nil
}

// Result is one statement's outcome in a transaction.
type Result struct {
	Rows     []Row `json:"rows"`
	RowCount int64 `json:"row_count"`
}

// Option changes one call. The options are the Python SDK's keyword arguments, and each says which
// functions read it; the others ignore it.
type Option func(*options)

type options struct {
	expectedRows  *int
	maxResultRows *int
	executionMode actionexecutor.ExecutionMode
	pageSize      int
	key           string
	ifExists      string
}

// ExpectedRows guards one statement (Execute, Query, Tx.Add) against a race: if it affects another
// number of rows, the whole call rolls back and fails. Transaction and Stream refuse it.
func ExpectedRows(n int) Option { return func(o *options) { o.expectedRows = &n } }

// MaxResultRows caps the rows a SELECT may return (Execute, Query, Transaction): more is an error,
// never a partial answer.
func MaxResultRows(n int) Option { return func(o *options) { o.maxResultRows = &n } }

// ExecutionMode runs any call of this package in mode instead of INLINE (e.g.
// actionexecutor.ExecutionModeDurable for long statements or retries).
func ExecutionMode(mode actionexecutor.ExecutionMode) Option {
	return func(o *options) { o.executionMode = mode }
}

// PageSize sets Stream's rows per page (default DefaultPageSize).
func PageSize(n int) Option { return func(o *options) { o.pageSize = n } }

// Key sets Stream's cursor column (default "id"): orderable, unique, NOT NULL, and selected.
// Stream sees SQL text and cannot check the first three: with a key that holds NULLs or
// repeats, rows are left out without an error.
func Key(column string) Option { return func(o *options) { o.key = column } }

// IfExists says what Create does when the dataset exists: "error" (the default) or what the
// platform accepts.
func IfExists(action string) Option { return func(o *options) { o.ifExists = action } }

func apply(opts []Option) options {
	o := options{executionMode: actionexecutor.ExecutionModeInline, pageSize: DefaultPageSize, key: IdColumn, ifExists: "error"}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

type wireStmt struct {
	SQL          string `json:"sql"`
	Args         []any  `json:"args,omitempty"`
	ExpectedRows *int   `json:"expected_rows,omitempty"`
}

type executeParams struct {
	Statements    []wireStmt `json:"statements"`
	MaxResultRows *int       `json:"max_result_rows,omitempty"`
}

func toWireStmt(st Statement, expectedRows *int) (wireStmt, error) {
	text, err := render(st)
	if err != nil {
		return wireStmt{}, err
	}
	ws := wireStmt{SQL: text.SQL, ExpectedRows: expectedRows}
	for i, arg := range text.Args {
		w, err := toWire(arg)
		if err != nil {
			return ws, &AgentDbError{Message: fmt.Sprintf("argument $%d %s", i+1, err), StatementIndex: -1}
		}
		ws.Args = append(ws.Args, w)
	}
	return ws, nil
}

// Execute runs one statement and returns its rows (one call, one Postgres transaction). A
// statement that cannot be built fails here and nothing is sent.
func Execute(ctx context.Context, st Statement, opts ...Option) ([]Row, error) {
	o := apply(opts)
	ws, err := toWireStmt(st, o.expectedRows)
	if err != nil {
		return nil, err
	}
	raw, err := call(ctx, ActionExecuteSql, executeParams{Statements: []wireStmt{ws}, MaxResultRows: o.maxResultRows}, o.executionMode)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Results []struct {
			Rows []Row `json:"rows"`
		} `json:"results"`
	}
	if err := pyjson.Unmarshal(raw, &resp); err != nil {
		return nil, &AgentDbError{Message: "agent_db_execute_sql returned an unreadable result: " + err.Error(), StatementIndex: -1}
	}
	if len(resp.Results) == 0 || resp.Results[0].Rows == nil {
		return []Row{}, nil
	}
	return resp.Results[0].Rows, nil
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

// Transaction starts a buffered transaction (Python: async with datasets.transaction() as tx).
// An ExpectedRows guard belongs to one statement: give it to Add. Given here it would guard
// nothing, so Commit refuses the transaction (Python refuses the argument).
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

// Stream reads a large result in pages with a keyset cursor, calling fn with each non-empty page.
// The statement is wrapped as a subquery: SELECT * FROM (<sql>) AS _zamp_page [WHERE key > $n]
// ORDER BY key LIMIT <page size>, so the cursor column must be among its selected columns. Give
// it a statement with no ORDER BY, LIMIT or OFFSET of its own: Python refuses those, and Stream
// sees SQL text, so it cannot.
func Stream(ctx context.Context, st Statement, fn func([]Row) error, opts ...Option) error {
	o := apply(opts)
	if o.expectedRows != nil {
		return &AgentDbError{Message: "stream() takes no expected_rows: it reads pages and guards no statement", StatementIndex: -1}
	}
	if o.pageSize < 1 {
		return &AgentDbError{Message: fmt.Sprintf("stream() needs a page size of at least 1, not %d", o.pageSize), StatementIndex: -1}
	}
	text, err := render(st)
	if err != nil {
		return err
	}
	quoted := `"` + strings.ReplaceAll(o.key, `"`, `""`) + `"`
	// What ends the statement must not break the parentheses put around it: a final ";" is
	// dropped, and the line break below lets a final "--" comment end before the ")".
	inner := strings.TrimRight(text.SQL, "; \t\r\n")
	var cursor any
	for {
		args := append([]any(nil), text.Args...)
		where := ""
		if cursor != nil {
			args = append(args, cursor)
			where = fmt.Sprintf(" WHERE _zamp_page.%s > $%d", quoted, len(args))
		}
		page := Stmt{SQL: fmt.Sprintf("SELECT * FROM (%s\n) AS _zamp_page%s ORDER BY _zamp_page.%s LIMIT %d", inner, where, quoted, o.pageSize), Args: args}
		rows, err := Execute(ctx, page, MaxResultRows(o.pageSize), ExecutionMode(o.executionMode))
		if err != nil {
			return err
		}
		if len(rows) > 0 {
			if _, ok := rows[0][o.key]; !ok {
				return &AgentDbError{Message: fmt.Sprintf("stream() needs an orderable unique column to page on and could not find %s among the statement's selected columns. Select it, or pass key='<column>'.", pyjson.ReprString(o.key)), StatementIndex: -1}
			}
			if err := fn(rows); err != nil {
				return err
			}
		}
		if len(rows) < o.pageSize {
			return nil
		}
		if cursor = rows[len(rows)-1][o.key]; cursor == nil {
			return &AgentDbError{Message: fmt.Sprintf("stream() cannot page past a NULL %s. Page on a NOT NULL unique column via key='<column>'.", pyjson.ReprString(o.key)), StatementIndex: -1}
		}
	}
}

// Column is one column of a described dataset.
type Column struct {
	Name        string  `json:"name"`
	Type        string  `json:"type"`
	Nullable    bool    `json:"nullable"`
	Length      *int64  `json:"length,omitempty"`
	Precision   *int64  `json:"precision,omitempty"`
	Scale       *int64  `json:"scale,omitempty"`
	ElementType *string `json:"element_type,omitempty"`
	Default     *string `json:"default,omitempty"`
}

// Dataset is one table as the platform describes it (Python builds a sqlalchemy.Table from it).
type Dataset struct {
	Name       string   `json:"name"`
	TableName  string   `json:"table_name"`
	Columns    []Column `json:"columns"`
	PrimaryKey []string `json:"primary_key"`
}

// Table fetches one dataset's schema; an unknown or forbidden one is an error.
func Table(ctx context.Context, name string, opts ...Option) (Dataset, error) {
	tables, err := describe(ctx, []string{name}, apply(opts).executionMode)
	if err != nil {
		return Dataset{}, err
	}
	d, ok := tables[name]
	if !ok {
		return Dataset{}, &AgentDbError{Message: fmt.Sprintf("dataset %s was not found, or you have no access to it.", pyjson.ReprString(name)), StatementIndex: -1}
	}
	return d, nil
}

// Tables fetches several datasets' schemas in one call, keyed by table name; the ones that do not
// exist or are not visible are absent.
func Tables(ctx context.Context, names []string, opts ...Option) (map[string]Dataset, error) {
	return describe(ctx, names, apply(opts).executionMode)
}

func describe(ctx context.Context, names []string, mode actionexecutor.ExecutionMode) (map[string]Dataset, error) {
	if names == nil {
		names = []string{}
	}
	raw, err := call(ctx, ActionDescribeDataset, map[string]any{"table_names": names}, mode)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Datasets []Dataset `json:"datasets"`
	}
	if err := pyjson.Unmarshal(raw, &resp); err != nil {
		return nil, &AgentDbError{Message: "agent_db_describe_dataset returned an unreadable result: " + err.Error(), StatementIndex: -1}
	}
	out := map[string]Dataset{}
	for _, d := range resp.Datasets {
		key := d.TableName
		if key == "" {
			key = d.Name
		}
		d.TableName = key
		out[key] = d
	}
	return out, nil
}

// Create runs one CREATE TABLE and describes the table back: use the returned Dataset, which
// carries the platform's injected id column.
func Create(ctx context.Context, createSQL, name string, opts ...Option) (Dataset, error) {
	o := apply(opts)
	params := struct {
		CreateSQL string `json:"create_sql"`
		IfExists  string `json:"if_exists"`
	}{strings.TrimSpace(createSQL), o.ifExists}
	if _, err := call(ctx, ActionCreateDataset, params, o.executionMode); err != nil {
		return Dataset{}, err
	}
	described, err := describe(ctx, []string{name}, o.executionMode)
	if err != nil {
		return Dataset{}, err
	}
	d, ok := described[name]
	if !ok {
		return Dataset{}, &AgentDbError{Message: fmt.Sprintf("dataset %s was created but the platform did not describe it back.", pyjson.ReprString(name)), StatementIndex: -1}
	}
	return d, nil
}

// Drop deletes a dataset and all of its rows. Irreversible.
func Drop(ctx context.Context, name string, opts ...Option) error {
	_, err := call(ctx, ActionDropDataset, map[string]any{"table_name": name}, apply(opts).executionMode)
	return err
}

// call runs one agent-DB action and returns the answer inside it (the Python SDK's
// db/utils/actions.call). Every failure is an *AgentDbError, except two that come back as they
// are: the caller's own cancellation or deadline (ctx), and a poll that ran out of time. In both
// the statement may have committed.
func call(ctx context.Context, action string, params any, mode actionexecutor.ExecutionMode) (json.RawMessage, error) {
	raw, err := actionexecutor.ExecuteRaw(ctx, action, params, actionexecutor.WithExecutionMode(mode))
	if err != nil {
		// ctx, not the error's kind: a request the platform did not answer in time also reads as a
		// deadline, and that one is a failed call (Python raises AgentDbError for it).
		if ctx.Err() != nil {
			return nil, err
		}
		var pe *actionexecutor.HttpClientError
		if errors.As(err, &pe) && pe.Kind == actionexecutor.KindTimeoutError {
			return nil, err
		}
		return nil, parseError(err.Error(), err)
	}
	top := pyjson.Object(raw)
	// A result shaped like the gateway's envelope {"id","status","result",...} is unwrapped.
	_, hasID := top["id"]
	_, hasStatus := top["status"]
	_, hasResult := top["result"]
	if hasID && hasStatus && hasResult {
		if status := pyjson.Str(top["status"]); status != string(actionexecutor.ActionStatusCompleted) {
			text := "unknown error"
			if e := top["error"]; pyjson.Truthy(e) {
				text = pyjson.Str(e)
			}
			return nil, parseError(fmt.Sprintf("Action %s %s: %s", pyjson.Str(top["id"]), status, text), nil)
		}
		raw = top["result"]
		top = pyjson.Object(raw)
	}
	// agent_db_execute_sql reports a failed body as {"success": false, "error": "..."}.
	if string(top["success"]) == "false" {
		text := action + " failed"
		if e := top["error"]; pyjson.Truthy(e) {
			text = pyjson.Str(e)
		}
		return nil, parseError(text, nil)
	}
	return raw, nil
}
