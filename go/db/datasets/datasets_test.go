package datasets_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/db/datasets"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/executor"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
	"github.com/Zampfi/zamp-sdk/go/v2/ztest"
)

func rows(rs ...map[string]any) map[string]any {
	out := []any{}
	for _, r := range rs {
		out = append(out, r)
	}
	return map[string]any{"results": []any{map[string]any{"rows": out, "row_count": len(rs)}}}
}

func TestExecuteSendsWireArgsInline(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows(map[string]any{"id": 1})) })
	ctx := p.Context(context.Background())
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	got, err := datasets.Execute(ctx, datasets.S(`SELECT id FROM t WHERE due < $1 AND blob = $2 AND d > $3`, at, []byte("hi"), 90*time.Second), datasets.ExpectedRows(1), datasets.MaxResultRows(5))
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	r, _ := p.Last(datasets.ActionExecuteSql)
	if r.Body["execution_mode"] != "INLINE" {
		t.Fatal("db calls default to INLINE, as the Python SDK on the API host")
	}
	if !strings.Contains(string(r.Raw), `"params": {"statements": [{"sql": "SELECT id FROM t WHERE due < $1 AND blob = $2 AND d > $3", "args": ["2026-12-21T10:00:00+00:00", "\\x6869", "0 days 90 seconds 0 microseconds"], "expected_rows": 1}], "max_result_rows": 5}`) {
		t.Fatalf("body %s", r.Raw)
	}
	if _, err := datasets.Execute(ctx, datasets.S("SELECT 1"), datasets.ExecutionMode(actionexecutor.ExecutionModeDurable)); err != nil {
		t.Fatal(err)
	}
	if r, _ := p.Last(datasets.ActionExecuteSql); r.Body["execution_mode"] != nil {
		t.Error("durable sent an execution mode")
	}
}

func TestErrors(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(r ztest.Request) ztest.Reply {
		return ztest.OK(map[string]any{"success": false, "error": "statement 1 failed [sqlstate=23505]: duplicate key"})
	})
	p.Handle(datasets.ActionDropDataset, func(ztest.Request) ztest.Reply { return ztest.HTTPError(403, "no access") })
	ctx := p.Context(context.Background())
	_, err := datasets.Execute(ctx, datasets.S("INSERT INTO t VALUES (1)"))
	var e *datasets.AgentDbError
	if !errors.As(err, &e) || e.Sqlstate != "23505" || e.StatementIndex != 1 || err.Error() != "statement 1 failed [sqlstate=23505]: duplicate key [sqlstate=23505] [statement 1]" {
		t.Fatalf("got %#v", err)
	}
	err = datasets.Drop(ctx, "t")
	var pe *actionexecutor.HttpClientError
	if !errors.As(err, &e) || !errors.As(err, &pe) || pe.StatusCode != 403 || e.Sqlstate != "" || e.StatementIndex != -1 {
		t.Fatalf("drop %#v", err)
	}
}

func TestEnvelopeShapedResultIsUnwrapped(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionDescribeDataset, func(ztest.Request) ztest.Reply {
		return ztest.OK(map[string]any{"id": "x9", "status": "FAILED", "result": nil, "error": "denied"})
	})
	ctx := p.Context(context.Background())
	_, err := datasets.Table(ctx, "t")
	var e *datasets.AgentDbError
	if !errors.As(err, &e) || e.ActionId != "x9" || e.ActionStatus != "FAILED" || err.Error() != "denied" {
		t.Fatalf("got %#v", err)
	}
}

func TestTableTransactionStream(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionDescribeDataset, func(ztest.Request) ztest.Reply {
		return ztest.OK(map[string]any{"datasets": []any{map[string]any{"name": "inv", "table_name": "inv", "columns": []any{map[string]any{"name": "id", "type": "integer", "nullable": false}}, "primary_key": []any{"id"}}}})
	})
	page := 0
	p.Handle(datasets.ActionExecuteSql, func(r ztest.Request) ztest.Reply {
		if len(r.Params["statements"].([]any)) == 2 {
			return ztest.OK(map[string]any{"results": []any{map[string]any{"rows": []any{}, "row_count": 1}, map[string]any{"rows": []any{map[string]any{"n": 2}}, "row_count": 1}}})
		}
		page++
		if page == 1 {
			return ztest.OK(rows(map[string]any{"id": 1}, map[string]any{"id": 2}))
		}
		return ztest.OK(rows(map[string]any{"id": 3}))
	})
	ctx := p.Context(context.Background())
	d, err := datasets.Table(ctx, "inv")
	if err != nil || d.PrimaryKey[0] != "id" {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err := datasets.Table(ctx, "nope"); err == nil || err.Error() != "dataset 'nope' was not found, or you have no access to it." {
		t.Errorf("missing table: %v", err)
	}
	tx := datasets.Transaction()
	if err := tx.Commit(ctx); err != nil || len(p.Calls()) != 2 {
		t.Fatal("an empty transaction sent something")
	}
	tx.Add(datasets.S("UPDATE t SET x = 1"), datasets.ExpectedRows(1))
	if i := tx.Add(datasets.S("SELECT count(*) AS n FROM t")); i != 1 {
		t.Fatal(i)
	}
	if err := tx.Commit(ctx); err != nil || fmt.Sprint(tx.Results[1].Rows[0]["n"]) != "2" {
		t.Fatalf("%+v %v", tx.Results, err)
	}
	var seen []string
	err = datasets.Stream(ctx, datasets.S("SELECT id FROM inv WHERE x = $1", "a"), func(rs []datasets.Row) error {
		for _, r := range rs {
			seen = append(seen, fmt.Sprint(r["id"]))
		}
		return nil
	}, datasets.PageSize(2))
	if err != nil || strings.Join(seen, ",") != "1,2,3" {
		t.Fatalf("stream %v %v", seen, err)
	}
	last, _ := p.Last(datasets.ActionExecuteSql)
	params, _ := json.Marshal(last.Params)
	if string(params) != `{"max_result_rows":2,"statements":[{"args":["a",2],"sql":"SELECT * FROM (SELECT id FROM inv WHERE x = $1\n) AS _zamp_page WHERE _zamp_page.\"id\" \u003e $2 ORDER BY _zamp_page.\"id\" LIMIT 2"}]}` {
		t.Errorf("page 2 params %s", params)
	}
}

func TestStreamRefusesANullCursor(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows(map[string]any{"id": nil})) })
	ctx := p.Context(context.Background())
	err := datasets.Stream(ctx, datasets.S("SELECT id FROM t"), func([]datasets.Row) error { return nil }, datasets.PageSize(1))
	if err == nil || err.Error() != "stream() cannot page past a NULL 'id'. Page on a NOT NULL unique column via key='<column>'." {
		t.Fatalf("%v", err)
	}
	err = datasets.Stream(ctx, datasets.S("SELECT id FROM t"), func([]datasets.Row) error { return nil }, datasets.Key("k"))
	if err == nil || !strings.HasPrefix(err.Error(), "stream() needs an orderable unique column to page on and could not find 'k'") {
		t.Fatalf("%v", err)
	}
}

func TestCreateDescribesBack(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionCreateDataset, func(ztest.Request) ztest.Reply { return ztest.OK(map[string]any{"success": true}) })
	p.Handle(datasets.ActionDescribeDataset, func(ztest.Request) ztest.Reply { return ztest.OK(map[string]any{"datasets": []any{}}) })
	ctx := p.Context(context.Background())
	_, err := datasets.Create(ctx, "  CREATE TABLE t (x text)\n", "t")
	if err == nil || err.Error() != "dataset 't' was created but the platform did not describe it back." {
		t.Fatalf("%v", err)
	}
	r, _ := p.Last(datasets.ActionCreateDataset)
	if r.Params["create_sql"] != "CREATE TABLE t (x text)" || r.Params["if_exists"] != "error" {
		t.Errorf("%v", r.Params)
	}
}

// sent gives the statements of the last agent_db_execute_sql request, as they went out.
func sent(t *testing.T, p *ztest.Platform) string {
	t.Helper()
	r, ok := p.Last(datasets.ActionExecuteSql)
	if !ok {
		t.Fatal("nothing was sent")
	}
	return string(r.Raw)
}

func TestASquirrelStatementIsSentWithPostgresPlaceholders(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows(map[string]any{"id": 7})) })
	ctx := p.Context(context.Background())

	// Written as squirrel writes it, with no placeholder setting.
	got, err := datasets.Execute(ctx, sq.Select("id").From("t").Where(sq.Eq{"status": "PENDING"}).Where(sq.Gt{"amount": 100}), datasets.MaxResultRows(5))
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	if body := sent(t, p); !strings.Contains(body, `"sql": "SELECT id FROM t WHERE status = $1 AND amount > $2", "args": ["PENDING", 100]`) ||
		!strings.Contains(body, `"max_result_rows": 5`) {
		t.Fatalf("body %s", body)
	}

	// A subquery keeps the numbers in order, a list becomes one placeholder per item, and "??"
	// is squirrel's way to write a "?" that is not a placeholder.
	inner := sq.Select("t_id").From("u").Where(sq.Eq{"flag": true})
	q := sq.Select("id").From("t").
		Where(sq.Eq{"kind": []string{"a", "b"}}).
		Where(sq.Expr("id IN (?)", inner)).
		Where(sq.Expr("tags ?? ?", "x"))
	if _, err := datasets.Execute(ctx, q); err != nil {
		t.Fatal(err)
	}
	if body := sent(t, p); !strings.Contains(body, `"sql": "SELECT id FROM t WHERE kind IN ($1,$2) AND id IN (SELECT t_id FROM u WHERE flag = $3) AND tags ? $4", "args": ["a", "b", true, "x"]`) {
		t.Fatalf("body %s", body)
	}

	// A statement already set to dollar placeholders goes out the same.
	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	if _, err := datasets.Execute(ctx, psql.Select("id").From("t").Where(sq.Eq{"status": "PENDING"})); err != nil {
		t.Fatal(err)
	}
	if body := sent(t, p); !strings.Contains(body, `"sql": "SELECT id FROM t WHERE status = $1", "args": ["PENDING"]`) {
		t.Fatalf("body %s", body)
	}

	// A pointer to a statement is the statement.
	byPointer := sq.Select("id").From("t").Where(sq.Eq{"status": "PENDING"})
	if _, err := datasets.Execute(ctx, &byPointer); err != nil {
		t.Fatal(err)
	}
	if body := sent(t, p); !strings.Contains(body, `"sql": "SELECT id FROM t WHERE status = $1", "args": ["PENDING"]`) {
		t.Fatalf("body %s", body)
	}
	text := datasets.S(`SELECT id FROM t WHERE a = $1`, 1)
	if _, err := datasets.Execute(ctx, &text); err != nil {
		t.Fatal(err)
	}
	if body := sent(t, p); !strings.Contains(body, `"sql": "SELECT id FROM t WHERE a = $1", "args": [1]`) {
		t.Fatalf("body %s", body)
	}

	// SQL text is sent as written: a "?" in it is left alone.
	if _, err := datasets.Execute(ctx, datasets.S(`SELECT id FROM t WHERE tags ? $1`, "x")); err != nil {
		t.Fatal(err)
	}
	if body := sent(t, p); !strings.Contains(body, `"sql": "SELECT id FROM t WHERE tags ? $1", "args": ["x"]`) {
		t.Fatalf("body %s", body)
	}
}

// Any other squirrel value given as the whole statement is converted as the four builders are.
func TestASquirrelExpressionIsSentWithPostgresPlaceholders(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows()) })
	ctx := p.Context(context.Background())
	late := sq.Select("id").From("t").Where(sq.Lt{"due": 5})
	deletion := sq.ConcatExpr("DELETE FROM t WHERE ", sq.Eq{"a": 1})
	for name, c := range map[string]struct {
		statement datasets.Statement
		want      string
	}{
		"an expression":               {sq.Expr("UPDATE t SET a = ? WHERE tags ?? ?", 1, "x"), `"sql": "UPDATE t SET a = $1 WHERE tags ? $2", "args": [1, "x"]`},
		"a pointer to one":            {&deletion, `"sql": "DELETE FROM t WHERE a = $1", "args": [1]`},
		"with a statement inside":     {sq.Expr("WITH late AS (?) SELECT id FROM late WHERE id > ?", late, 7), `"sql": "WITH late AS (SELECT id FROM t WHERE due < $1) SELECT id FROM late WHERE id > $2", "args": [5, 7]`},
		"expressions put together":    {sq.ConcatExpr("DELETE FROM t WHERE ", sq.Eq{"a": 1}, " OR ", sq.Eq{"b": 2}), `"sql": "DELETE FROM t WHERE a = $1 OR b = $2", "args": [1, 2]`},
		"written with $1 already":     {sq.Expr("UPDATE t SET a = $1", 1), `"sql": "UPDATE t SET a = $1", "args": [1]`},
		"a statement of another kind": {otherStatement{sql: "SELECT id FROM t WHERE tags ? $1", args: []any{"x"}}, `"sql": "SELECT id FROM t WHERE tags ? $1", "args": ["x"]`},
	} {
		if _, err := datasets.Execute(ctx, c.statement); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if body := sent(t, p); !strings.Contains(body, c.want) {
			t.Errorf("%s: body %s\nwant %s", name, body, c.want)
		}
	}
}

func TestATransactionAndAStreamTakeSquirrelStatements(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(r ztest.Request) ztest.Reply {
		n := len(r.Params["statements"].([]any))
		results := make([]any, n)
		for i := range results {
			results[i] = map[string]any{"rows": []any{map[string]any{"id": 1}}, "row_count": 1}
		}
		return ztest.OK(map[string]any{"results": results})
	})
	ctx := p.Context(context.Background())

	tx := datasets.Transaction()
	tx.Add(sq.Insert("t").Columns("a", "b").Values(1, "x").Values(2, "y"))
	tx.Add(sq.Update("t").Set("a", 3).Where(sq.Eq{"id": 7}), datasets.ExpectedRows(1))
	tx.Add(sq.Delete("t").Where(sq.Eq{"id": 8}))
	tx.Add(datasets.S(`UPDATE t SET a = a + 1 WHERE id = $1`, 9))
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	want := `"statements": [{"sql": "INSERT INTO t (a,b) VALUES ($1,$2),($3,$4)", "args": [1, "x", 2, "y"]}, ` +
		`{"sql": "UPDATE t SET a = $1 WHERE id = $2", "args": [3, 7], "expected_rows": 1}, ` +
		`{"sql": "DELETE FROM t WHERE id = $1", "args": [8]}, ` +
		`{"sql": "UPDATE t SET a = a + 1 WHERE id = $1", "args": [9]}]`
	if body := sent(t, p); !strings.Contains(body, want) {
		t.Fatalf("body %s", body)
	}

	// Stream puts its page cursor after the statement's own arguments.
	calls := 0
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply {
		if calls++; calls == 1 {
			return ztest.OK(rows(map[string]any{"id": 1}))
		}
		return ztest.OK(rows())
	})
	pages := 0
	err := datasets.Stream(ctx, sq.Select("id").From("t").Where(sq.Eq{"status": "PENDING"}),
		func([]datasets.Row) error { pages++; return nil }, datasets.PageSize(1))
	if err != nil || pages != 1 || calls != 2 {
		t.Fatalf("%v after %d pages and %d calls", err, pages, calls)
	}
	if body := sent(t, p); !strings.Contains(body, `"sql": "SELECT * FROM (SELECT id FROM t WHERE status = $1\n) AS _zamp_page WHERE _zamp_page.\"id\" > $2 ORDER BY _zamp_page.\"id\" LIMIT 1", "args": ["PENDING", 1]`) {
		t.Fatalf("body %s", body)
	}
}

// otherStatement is a statement that is neither squirrel's nor S: anything with ToSql is taken.
type otherStatement struct {
	sql  string
	args []any
}

func (o otherStatement) ToSql() (string, []any, error) { return o.sql, o.args, nil }

func TestAStatementThatCannotBeBuiltSendsNothing(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows(map[string]any{"id": 7})) })
	ctx := p.Context(context.Background())
	noSet := sq.Update("t").Where(sq.Eq{"id": 7}) // squirrel refuses an update with nothing to set

	refused := func(what string, err error) {
		t.Helper()
		var e *datasets.AgentDbError
		if !errors.As(err, &e) || e.StatementIndex != -1 || len(p.Requests()) != 0 {
			t.Fatalf("%s: got %#v after %d requests", what, err, len(p.Requests()))
		}
	}
	_, err := datasets.Execute(ctx, noSet)
	refused("Execute", err)
	if !strings.Contains(err.Error(), "at least one Set clause") {
		t.Fatalf("%v", err)
	}
	tx := datasets.Transaction()
	tx.Add(sq.Insert("t").Columns("a").Values(1))
	tx.Add(noSet)
	refused("Commit", tx.Commit(ctx))
	refused("Stream", datasets.Stream(ctx, noSet, func([]datasets.Row) error { return nil }))
	_, err = datasets.Execute(ctx, nil)
	refused("no statement", err)
	var none *sq.SelectBuilder
	_, err = datasets.Execute(ctx, none)
	refused("a nil pointer to a statement", err)

	// Any other type with ToSql is sent as it renders itself.
	if _, err := datasets.Execute(ctx, otherStatement{sql: "SELECT id FROM t WHERE a = $1", args: []any{1}}); err != nil {
		t.Fatal(err)
	}
	if body := sent(t, p); !strings.Contains(body, `"sql": "SELECT id FROM t WHERE a = $1", "args": [1]`) {
		t.Fatalf("body %s", body)
	}
}

func TestExpectedRowsInTheWrongPlaceIsRefused(t *testing.T) {
	p := ztest.New(t)
	sent := 0
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { sent++; return ztest.OK(rows()) })
	ctx := p.Context(context.Background())

	tx := datasets.Transaction(datasets.ExpectedRows(1))
	tx.Add(datasets.S("UPDATE t SET x = 1"))
	var dbErr *datasets.AgentDbError
	if err := tx.Commit(ctx); !errors.As(err, &dbErr) || !strings.Contains(err.Error(), "pass ExpectedRows to Add") {
		t.Fatalf("Transaction(ExpectedRows) must be refused at Commit, got %v", err)
	}
	err := datasets.Stream(ctx, datasets.S("SELECT id FROM t"), func([]datasets.Row) error { return nil }, datasets.ExpectedRows(1))
	if !errors.As(err, &dbErr) || !strings.Contains(err.Error(), "stream() takes no expected_rows") {
		t.Fatalf("Stream(ExpectedRows) must be refused, got %v", err)
	}
	if sent != 0 {
		t.Fatalf("a refused call must send nothing, sent %d", sent)
	}
}

// A call the platform does not answer in time is a failed database call like any other (Python
// raises AgentDbError); only the caller's own deadline or cancellation comes back as it is.
func TestARequestTimeoutIsAnAgentDbError(t *testing.T) {
	p := ztest.New(t)
	release := make(chan struct{})
	defer close(release)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { <-release; return ztest.OK(rows()) })
	var asked []time.Duration
	defer executor.SetRequestTimeout(func(d time.Duration) time.Duration { asked = append(asked, d); return 50 * time.Millisecond })()
	ctx := p.Context(context.Background())

	_, err := datasets.Execute(ctx, datasets.S("UPDATE t SET v = 1"))
	var e *datasets.AgentDbError
	var pe *actionexecutor.HttpClientError
	if !errors.As(err, &e) || !errors.As(err, &pe) || err.Error() != "Request timed out:" {
		t.Fatalf("the SDK's own timeout: got %#v", err)
	}
	if len(asked) != 1 || asked[0] != 70*time.Second {
		t.Fatalf("an INLINE call waits the platform's 60 s plus 10 s, got %v", asked)
	}

	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if _, err = datasets.Execute(short, datasets.S("UPDATE t SET v = 1")); errors.As(err, &e) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the caller's deadline: got %#v", err)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if _, err = datasets.Execute(stopped, datasets.S("UPDATE t SET v = 1")); errors.As(err, &e) || !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller's cancellation: got %#v", err)
	}
}

type blob []byte

// A pointer to a time, a duration or bytes, and a named byte type, travel like the plain value.
// Inside a list or a map they have no wire form, so the call is refused and nothing is sent.
func TestArgumentsJSONCannotCarry(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows()) })
	ctx := p.Context(context.Background())
	raw, wait, at := []byte("hi"), 90*time.Second, time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	var noBytes *[]byte
	var noWait *time.Duration
	args := []any{&raw, blob("hi"), &wait, &at, noBytes, noWait, json.RawMessage(`{"a":1}`), []string{"a"}, []int{1}}
	if _, err := datasets.Execute(ctx, datasets.S("SELECT 1", args...)); err != nil {
		t.Fatal(err)
	}
	r, _ := p.Last(datasets.ActionExecuteSql)
	want := `"args": ["\\x6869", "\\x6869", "0 days 90 seconds 0 microseconds", "2026-12-21T10:00:00+00:00", null, null, {"a": 1}, ["a"], [1]]`
	if !strings.Contains(string(r.Raw), want) {
		t.Fatalf("body %s\nwant %s", r.Raw, want)
	}

	sent := len(p.Requests())
	for _, bad := range []any{[][]byte{raw}, []time.Duration{wait}, []any{"a", raw}, map[string]any{"k": []any{wait}}, []*time.Duration{&wait}} {
		_, err := datasets.Execute(ctx, datasets.S("SELECT $1, $2", 1, bad))
		var e *datasets.AgentDbError
		if !errors.As(err, &e) || !strings.Contains(err.Error(), "argument $2") {
			t.Fatalf("%T: got %v", bad, err)
		}
		tx := datasets.Transaction()
		tx.Add(datasets.S("SELECT 1"))
		tx.Add(datasets.S("SELECT $1", bad))
		if err := tx.Commit(ctx); !errors.As(err, &e) || !strings.Contains(err.Error(), "argument $1") {
			t.Fatalf("transaction %T: got %v", bad, err)
		}
	}
	if len(p.Requests()) != sent {
		t.Fatal("a refused argument still sent a request")
	}
}

type window struct {
	Name string        `json:"name"`
	Wait time.Duration `json:"wait"`
}

type innerWindow struct{ Wait time.Duration }

type chain struct{ Next, Prev *chain }

// ownForm writes itself, so what is inside it does not reach the wire.
type ownForm struct{ Wait time.Duration }

func (o *ownForm) MarshalJSON() ([]byte, error) { return json.Marshal(o.Wait.String()) }

// A struct is sent as its JSON, so a duration or bytes in a field of it would go out as nanoseconds
// or base64: refused like one in a list.
func TestAStructArgumentThatHoldsADurationOrBytesIsRefused(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows()) })
	ctx := p.Context(context.Background())
	inner := &window{Name: "a", Wait: time.Second}
	for name, bad := range map[string]any{
		"a duration":                  window{},
		"a pointer to the struct":     inner,
		"bytes":                       struct{ Blob []byte }{[]byte("hi")},
		"through pointers":            struct{ At **window }{&inner},
		"in a struct in a list":       []window{{}},
		"in a struct in a map":        map[string]any{"k": window{}},
		"in a list in a struct":       struct{ Waits []time.Duration }{[]time.Duration{1}},
		"in an embedded struct":       struct{ innerWindow }{},
		"in a field of any type":      struct{ V any }{time.Second},
		"in the second of two shared": struct{ A, B any }{&chain{}, inner},
	} {
		_, err := datasets.Execute(ctx, datasets.S("SELECT $1", bad))
		var e *datasets.AgentDbError
		if !errors.As(err, &e) || !strings.HasPrefix(err.Error(), "argument $1 holds a []byte or a time.Duration inside ") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if n := len(p.Requests()); n != 0 {
		t.Fatalf("a refused argument sent %d requests", n)
	}

	// What JSON does not send, or sends in a form of its own, is no reason to refuse.
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		arg  any
		want string
	}{
		"plain fields":        {struct{ A, B any }{1, []string{"x"}}, `{"A": 1, "B": ["x"]}`},
		"a time":              {struct{ At time.Time }{at}, `{"At": "2026-12-21T10:00:00Z"}`},
		"a nil pointer":       {struct{ Wait *time.Duration }{}, `{"Wait": null}`},
		"an unexported field": {struct{ wait time.Duration }{time.Second}, `{}`},
		"a field left out": {struct {
			Wait time.Duration `json:"-"`
		}{}, `{}`},
		"a field that is written": {&struct{ Own ownForm }{ownForm{time.Second}}, `{"Own": "1s"}`},
	} {
		if _, err := datasets.Execute(ctx, datasets.S("SELECT $1", c.arg)); err != nil {
			t.Errorf("%s: %v", name, err)
		} else if body := sent(t, p); !strings.Contains(body, `"args": [`+c.want+`]`) {
			t.Errorf("%s: body %s\nwant %s", name, body, c.want)
		}
	}

	// Two structs that point at each other are the JSON encoder's error, at once.
	a, b := &chain{}, &chain{}
	a.Next, a.Prev, b.Next, b.Prev = b, b, a, a
	requests := len(p.Requests())
	if _, err := datasets.Execute(ctx, datasets.S("SELECT $1", a)); err == nil || len(p.Requests()) != requests {
		t.Errorf("structs that hold each other: got %v after %d more requests", err, len(p.Requests())-requests)
	}
}

func TestStreamRefusesAPageSizeBelowOne(t *testing.T) {
	p := ztest.New(t)
	ctx := p.Context(context.Background())
	for _, n := range []int{0, -5} {
		err := datasets.Stream(ctx, datasets.S("SELECT id FROM t"), func([]datasets.Row) error { return nil }, datasets.PageSize(n))
		var e *datasets.AgentDbError
		if !errors.As(err, &e) || len(p.Requests()) != 0 {
			t.Fatalf("page size %d: got %v after %d requests", n, err, len(p.Requests()))
		}
	}
}

func TestDecodeRowsKeepsEveryDigit(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply {
		return ztest.OK(rows(map[string]any{"id": json.Number("9007199254740993"), "meta": map[string]any{"n": json.Number("9007199254740993")}}))
	})
	got, err := datasets.Execute(p.Context(context.Background()), datasets.S("SELECT id, meta FROM t"))
	if err != nil {
		t.Fatal(err)
	}
	var typed []struct {
		ID   int64          `json:"id"`
		Meta map[string]any `json:"meta"`
	}
	if err := datasets.DecodeRows(got, &typed); err != nil || typed[0].ID != 9007199254740993 || fmt.Sprint(typed[0].Meta["n"]) != "9007199254740993" {
		t.Fatalf("%+v %v", typed, err)
	}
}

// Results answer the statements one for one. An answer with another number of results is an
// error: the caller indexes Results with what Add returned, and a short list would panic there.
func TestCommitRefusesAnAnswerWithTheWrongNumberOfResults(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply {
		return ztest.OK(map[string]any{"results": []any{map[string]any{"rows": []any{}, "row_count": 1}}})
	})
	tx := datasets.Transaction()
	tx.Add(datasets.S("UPDATE t SET v = 1"))
	second := tx.Add(datasets.S("SELECT count(*) AS n FROM t"))
	err := tx.Commit(p.Context(context.Background()))
	var e *datasets.AgentDbError
	if !errors.As(err, &e) || !strings.Contains(err.Error(), "1 results for 2 statements") {
		t.Fatalf("got %v (second statement's index %d, results %d)", err, second, len(tx.Results))
	}
}

// A transaction is sent at most once, whatever came of it: sent again, its statements would be
// written twice.
func TestATransactionIsSentAtMostOnce(t *testing.T) {
	succeeded := ztest.OK(map[string]any{"results": []any{map[string]any{"rows": []any{}, "row_count": 1}}})
	statementFailed := ztest.OK(map[string]any{"success": false, "error": "no"})
	refused, unreadable := ztest.HTTPError(422, "no"), ztest.OK("no results")
	for name, c := range map[string]struct {
		reply  *ztest.Reply // nil: none
		stops  bool         // the caller, once the request is there
		failed bool
	}{
		"it succeeded":                {&succeeded, false, false},
		"a statement failed":          {&statementFailed, false, true},
		"the platform refused it":     {&refused, false, true},
		"the answer was no good":      {&unreadable, false, true},
		"the platform did not answer": {nil, false, true},
		"the caller stopped waiting":  {nil, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			p := ztest.New(t)
			release := make(chan struct{})
			defer close(release)
			ctx := p.Context(context.Background())
			first, stop := context.WithCancel(ctx)
			defer stop()
			p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply {
				if c.stops {
					stop()
				}
				if c.reply == nil {
					<-release
					return succeeded
				}
				return *c.reply
			})
			if c.reply == nil && !c.stops {
				defer executor.SetRequestTimeout(func(time.Duration) time.Duration { return 200 * time.Millisecond })()
			}
			tx := datasets.Transaction()
			tx.Add(datasets.S("UPDATE t SET a = a + 1"))
			if err := tx.Commit(first); (err != nil) != c.failed || errors.Is(err, datasets.ErrTxDone) {
				t.Fatalf("the first Commit: %v", err)
			}
			results := len(tx.Results)
			again := func(what string) {
				t.Helper()
				var e *datasets.AgentDbError
				if err := tx.Commit(ctx); !errors.Is(err, datasets.ErrTxDone) || !errors.As(err, &e) || e.StatementIndex != -1 {
					t.Errorf("%s: got %#v", what, err)
				}
				if n := len(p.Requests()); n != 1 || len(tx.Results) != results {
					t.Errorf("%s: %d requests, %d results", what, n, len(tx.Results))
				}
			}
			again("a second Commit")
			tx.Add(datasets.S("UPDATE t SET b = 1"))
			again("a Commit after another Add")
			tx.Add(nil)
			again("a Commit after an Add that failed")
		})
	}
}

// A Commit that sent nothing can be called again: there is nothing it could write twice.
func TestACommitThatSentNothingCanBeRepeated(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply {
		return ztest.OK(map[string]any{"results": []any{map[string]any{"rows": []any{}, "row_count": 1}}})
	})
	ctx := p.Context(context.Background())
	tx := datasets.Transaction()
	for i := 0; i < 2; i++ {
		if err := tx.Commit(ctx); err != nil || len(p.Requests()) != 0 {
			t.Fatalf("an empty transaction: %v after %d requests", err, len(p.Requests()))
		}
	}
	tx.Add(datasets.S("UPDATE t SET a = 1"))
	// A context that had already ended sends nothing either.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if err := tx.Commit(gone); !errors.Is(err, context.Canceled) || len(p.Requests()) != 0 {
		t.Fatalf("with a cancelled context: %v after %d requests", err, len(p.Requests()))
	}
	delete(p.Env, zampcontext.EnvAuthToken)
	if err := tx.Commit(ctx); !errors.Is(err, actionexecutor.ErrMissingConfig) || len(p.Requests()) != 0 {
		t.Fatalf("without a token: %v after %d requests", err, len(p.Requests()))
	}
	p.Env[zampcontext.EnvAuthToken] = ztest.Token
	if err := tx.Commit(ctx); err != nil || len(p.Requests()) != 1 {
		t.Fatalf("with the token: %v after %d requests", err, len(p.Requests()))
	}
}

// The stage of a failed call can be read through the AgentDbError around it. A statement that the
// database refused is no failed call: its SQLSTATE says what happened.
func TestTheStageOfAFailedCallThroughAnAgentDbError(t *testing.T) {
	p := ztest.New(t)
	ctx := p.Context(context.Background())
	stages := []error{actionexecutor.ErrValidation, actionexecutor.ErrMissingConfig, actionexecutor.ErrRequestFailed,
		actionexecutor.ErrInvalidResponse, actionexecutor.ErrActionFailed, actionexecutor.ErrActionTimeout}
	for name, c := range map[string]struct {
		reply ztest.Reply
		want  error
	}{
		"refused":   {ztest.HTTPError(403, "no access"), actionexecutor.ErrRequestFailed},
		"failed":    {ztest.Failed("down"), actionexecutor.ErrActionFailed},
		"unknown":   {ztest.Reply{Body: map[string]any{"status": "WEIRD"}}, actionexecutor.ErrInvalidResponse},
		"statement": {ztest.OK(map[string]any{"success": false, "error": "statement 0 failed [sqlstate=23505]: duplicate"}), nil},
	} {
		p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return c.reply })
		_, err := datasets.Execute(ctx, datasets.S("SELECT 1"))
		var e *datasets.AgentDbError
		if !errors.As(err, &e) {
			t.Fatalf("%s: got %#v", name, err)
		}
		for _, stage := range stages {
			if errors.Is(err, stage) != (stage == c.want) {
				t.Errorf("%s: errors.Is(%v, %v) is %v", name, err, stage, stage != c.want)
			}
		}
	}
}

// A zone whose offset has seconds (old local-time zones) keeps them, as Python's isoformat does:
// cut to minutes, the value would name another instant.
func TestATimeKeepsTheSecondsOfItsOffset(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows()) })
	east := time.Date(1890, 1, 1, 12, 0, 0, 0, time.FixedZone("LMT", 19270))
	west := time.Date(1890, 1, 1, 12, 0, 0, 123456000, time.FixedZone("LMT", -19270))
	ist := time.Date(2026, 1, 1, 12, 0, 0, 0, time.FixedZone("IST", 19800))
	if _, err := datasets.Execute(p.Context(context.Background()), datasets.S("SELECT $1, $2, $3", east, west, ist)); err != nil {
		t.Fatal(err)
	}
	r, _ := p.Last(datasets.ActionExecuteSql)
	want := `"args": ["1890-01-01T12:00:00+05:21:10", "1890-01-01T12:00:00.123456-05:21:10", "2026-01-01T12:00:00+05:30"]`
	if !strings.Contains(string(r.Raw), want) {
		t.Fatalf("body %s\nwant %s", r.Raw, want)
	}
}

// A database/sql value (sql.NullString, a UUID or decimal type with a Value method) is sent as the
// value it hands a database, not as the struct it is.
func TestArgumentsThatKnowTheirDatabaseValue(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows()) })
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	args := []any{sql.NullString{String: "open", Valid: true}, sql.NullString{}, sql.NullInt64{Int64: 7, Valid: true},
		sql.NullTime{Time: at, Valid: true}, &sql.NullString{String: "p", Valid: true}}
	if _, err := datasets.Execute(p.Context(context.Background()), datasets.S("SELECT 1", args...)); err != nil {
		t.Fatal(err)
	}
	r, _ := p.Last(datasets.ActionExecuteSql)
	if want := `"args": ["open", null, 7, "2026-12-21T10:00:00+00:00", "p"]`; !strings.Contains(string(r.Raw), want) {
		t.Fatalf("body %s\nwant %s", r.Raw, want)
	}
}

// A pointer to a list is checked like the list, and a value that holds itself is an error, not a
// crash.
func TestArgumentsBehindAPointerAndCycles(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows()) })
	ctx := p.Context(context.Background())
	waits, names := []time.Duration{time.Second}, []string{"a", "b"}
	var e *datasets.AgentDbError
	if _, err := datasets.Execute(ctx, datasets.S("SELECT $1", &waits)); !errors.As(err, &e) || !strings.Contains(err.Error(), "argument $1") {
		t.Fatalf("a pointer to a list of durations: got %v", err)
	}
	if _, err := datasets.Execute(ctx, datasets.S("SELECT $1", &names)); err != nil {
		t.Fatal(err)
	}
	if r, _ := p.Last(datasets.ActionExecuteSql); !strings.Contains(string(r.Raw), `"args": [["a", "b"]]`) {
		t.Fatalf("body %s", r.Raw)
	}
	loop := map[string]any{}
	loop["self"] = loop
	sent := len(p.Requests())
	if _, err := datasets.Execute(ctx, datasets.S("SELECT $1", loop)); err == nil || len(p.Requests()) != sent {
		t.Fatalf("a value that holds itself: got %v after %d more requests", err, len(p.Requests())-sent)
	}
}

// Stream wraps the statement in parentheses, so what ends the statement must not break them.
func TestStreamTakesAStatementWithAnEndingOrAComment(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows(map[string]any{"id": 1})) })
	ctx := p.Context(context.Background())
	for sql, want := range map[string]string{
		"SELECT id FROM t; \n":       "SELECT * FROM (SELECT id FROM t\n) AS _zamp_page ORDER BY",
		"SELECT id FROM t -- newest": "SELECT * FROM (SELECT id FROM t -- newest\n) AS _zamp_page ORDER BY",
	} {
		if err := datasets.Stream(ctx, datasets.S(sql), func([]datasets.Row) error { return nil }); err != nil {
			t.Fatal(err)
		}
		r, _ := p.Last(datasets.ActionExecuteSql)
		got, _ := r.Params["statements"].([]any)[0].(map[string]any)["sql"].(string)
		if !strings.HasPrefix(got, want) {
			t.Errorf("for %q the page statement is %q", sql, got)
		}
	}
}

func TestADurationIsSentAsPythonWritesATimedelta(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply { return ztest.OK(rows()) })
	ctx := p.Context(context.Background())
	const day = 24 * time.Hour
	// Below zero the days go down and the rest stays positive, as in Python's timedelta.
	_, err := datasets.Execute(ctx, datasets.S(`SELECT $1, $2, $3, $4`, -time.Microsecond, -day, 36*time.Hour+1500*time.Millisecond, 104250*day-time.Microsecond))
	if err != nil {
		t.Fatal(err)
	}
	want := `"args": ["-1 days 86399 seconds 999999 microseconds", "-1 days 0 seconds 0 microseconds", "1 days 43201 seconds 500000 microseconds", "104249 days 86399 seconds 999999 microseconds"]`
	if body := sent(t, p); !strings.Contains(body, want) {
		t.Fatalf("body %s", body)
	}
}

func TestAStubReplyWithoutAStatusAnswers200(t *testing.T) {
	p := ztest.New(t)
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply {
		return ztest.Reply{Body: map[string]any{"status": "COMPLETED", "result": rows(map[string]any{"id": 1}), "error": nil}}
	})
	got, err := datasets.Execute(p.Context(context.Background()), datasets.S(`SELECT id FROM t`))
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
}
