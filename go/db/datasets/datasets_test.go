package datasets_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/db/datasets"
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
	if string(params) != `{"max_result_rows":2,"statements":[{"args":["a",2],"sql":"SELECT * FROM (SELECT id FROM inv WHERE x = $1) AS _zamp_page WHERE _zamp_page.\"id\" \u003e $2 ORDER BY _zamp_page.\"id\" LIMIT 2"}]}` {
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

// fakeBuilder stands in for a query builder such as squirrel: anything with ToSql.
type fakeBuilder struct {
	sql  string
	args []any
	err  error
}

func (b fakeBuilder) ToSql() (string, []any, error) { return b.sql, b.args, b.err }

func TestQueryAndFromTakeAQueryBuilder(t *testing.T) {
	p := ztest.New(t)
	sent := 0
	p.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply {
		sent++
		return ztest.OK(rows(map[string]any{"id": 7}))
	})
	ctx := p.Context(context.Background())
	q := fakeBuilder{sql: "SELECT id FROM t WHERE status = $1 AND amount > $2", args: []any{"PENDING", 100}}

	got, err := datasets.Query(ctx, q, datasets.MaxResultRows(5))
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	r, _ := p.Last(datasets.ActionExecuteSql)
	if !strings.Contains(string(r.Raw), `"sql": "SELECT id FROM t WHERE status = $1 AND amount > $2", "args": ["PENDING", 100]`) ||
		!strings.Contains(string(r.Raw), `"max_result_rows": 5`) {
		t.Fatalf("body %s", r.Raw)
	}

	// From gives a Stmt, so the same statement can go into a transaction.
	st, err := datasets.From(q)
	if err != nil || st.SQL != q.sql || len(st.Args) != 2 {
		t.Fatalf("%#v %v", st, err)
	}
	tx := datasets.Transaction()
	tx.Add(st, datasets.ExpectedRows(1))
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r, _ := p.Last(datasets.ActionExecuteSql); !strings.Contains(string(r.Raw), `"expected_rows": 1`) {
		t.Fatalf("body %s", r.Raw)
	}

	// A statement that cannot be built fails as a *datasets.AgentDbError and nothing is sent.
	before := sent
	_, err = datasets.Query(ctx, fakeBuilder{err: errors.New("update statements must have at least one Set clause")})
	var e *datasets.AgentDbError
	if !errors.As(err, &e) || e.StatementIndex != -1 || !strings.Contains(err.Error(), "at least one Set clause") || sent != before {
		t.Fatalf("got %#v, sent %d of %d", err, sent, before)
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
