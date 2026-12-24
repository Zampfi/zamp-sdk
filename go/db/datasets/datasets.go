// Package datasets is the agent-managed database (datasets). One platform round trip per Execute, per
// Transaction commit (one Postgres transaction), per Table / Tables, per Stream page.
//
//	rows, err := datasets.Execute(ctx, sq.Select("id", "amount").From("invoices").Where(sq.Eq{"status": "open"}))
//
// A statement is a squirrel statement (github.com/Masterminds/squirrel, imported as sq above), or S:
// SQL text with positional $1..$n arguments, where squirrel has no builder for the statement. It is
// sent as {"statements": [{"sql", "args"?, "expected_rows"?}], "max_result_rows"?} to
// agent_db_execute_sql, INLINE unless the call says otherwise.
//
// Every failure is an *AgentDbError. Two things are not failures of the database call and come back
// as they are: the caller's own cancellation or deadline (errors.Is context.Canceled /
// context.DeadlineExceeded), and a DURABLE call still running when the poll window ends (errors.Is
// actionexecutor.ErrActionTimeout).
package datasets

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
)

// Row is one result row, column name to value (numbers as json.Number).
type Row = map[string]any

// Option changes one call. Each option says which functions read it; the others ignore it.
type Option func(*options)

type options struct {
	expectedRows  *int
	maxResultRows *int
	executionMode actionexecutor.ExecutionMode
	pageSize      int
	key           string
	ifExists      string
}

// ExpectedRows guards one statement (Execute, Tx.Add) against a race: if it affects another
// number of rows, the whole call rolls back and fails. Transaction and Stream refuse it.
func ExpectedRows(n int) Option { return func(o *options) { o.expectedRows = &n } }

// MaxResultRows caps the rows a SELECT may return (Execute, Transaction): more is an error,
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

// Stream reads a large result in pages with a keyset cursor, calling fn with each non-empty page.
// The statement is wrapped as a subquery: SELECT * FROM (<sql>) AS _zamp_page [WHERE key > $n]
// ORDER BY key LIMIT <page size>, so the cursor column must be among its selected columns. Give
// it a statement with no ORDER BY, LIMIT or OFFSET of its own: Stream sees SQL text, so it cannot
// refuse one that has them.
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

// Dataset is one table as the platform describes it: what Table, Tables and Create return.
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

// DecodeRows decodes rows into dst (a pointer to a slice of structs, or anything
// encoding/json accepts) through JSON, so struct tags name the columns. A number in an untyped
// field stays a json.Number, as in a Row: no digit is lost.
func DecodeRows(rows []Row, dst any) error {
	data, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	return pyjson.Unmarshal(data, dst)
}
