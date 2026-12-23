// Package conformance runs the shared cases in ../../conformance/cases against the Go SDK. The
// Python runner, python/conformance/conformance_test.py, runs the same files against the Python SDK: a case
// that passes in one and fails in the other is drift. The format is in conformance/README.md.
//
// Set ZAMP_CONFORMANCE_CASES to run other case files (a directory or one file).
package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/db/datasets"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
	"github.com/Zampfi/zamp-sdk/go/v2/ztest"
)

const (
	token        = "conformance-token"
	markerPrefix = "__ZAMP_SDK_"
)

type suite struct {
	Cases []json.RawMessage `json:"cases"`
}

type testCase struct {
	Name           string            `json:"name"`
	Env            map[string]string `json:"env"`
	UnsetEnv       []string          `json:"unset_env"`
	AmbientBaseURL string            `json:"ambient_base_url"`
	Call           json.RawMessage   `json:"call"`
	Responses      []struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body"`
	} `json:"responses"`
	Expect json.RawMessage `json:"expect"`
}

type expectation struct {
	Requests []struct {
		Method        string            `json:"method"`
		Path          string            `json:"path"`
		Headers       map[string]string `json:"headers"`
		AbsentHeaders []string          `json:"absent_headers"`
		Body          json.RawMessage   `json:"body"`
	} `json:"requests"`
	HasRequests   bool            `json:"-"`
	Result        json.RawMessage `json:"result"`
	Error         *string         `json:"error"`
	ExitCode      *int            `json:"exit_code"`
	StdoutMarkers []string        `json:"stdout_markers"`
}

type seen struct {
	method, path string
	header       http.Header
	body         []byte
}

func casesDir() string {
	if p := os.Getenv("ZAMP_CONFORMANCE_CASES"); p != "" {
		return p
	}
	return filepath.Join("..", "..", "conformance", "cases")
}

func TestConformance(t *testing.T) {
	root := casesDir()
	files := []string{root}
	if info, err := os.Stat(root); err != nil {
		t.Fatal(err)
	} else if info.IsDir() {
		files, _ = filepath.Glob(filepath.Join(root, "*.json"))
		sort.Strings(files)
	}
	total := 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var s suite
		if err := json.Unmarshal(data, &s); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		stem := strings.TrimSuffix(filepath.Base(file), ".json")
		for _, raw := range s.Cases {
			var c testCase
			if err := json.Unmarshal(raw, &c); err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			total++
			t.Run(stem+"/"+c.Name, func(t *testing.T) { runCase(t, c) })
		}
	}
	if total == 0 {
		t.Fatal("no cases")
	}
	t.Logf("%d cases", total)
}

func runCase(t *testing.T, c testCase) {
	var (
		mu   sync.Mutex
		got  []seen
		next int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, seen{r.Method, r.URL.Path, r.Header.Clone(), raw})
		i := next
		next++
		mu.Unlock()
		if i >= len(c.Responses) {
			w.WriteHeader(599)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(c.Responses[i].Status)
		_, _ = w.Write(c.Responses[i].Body)
	}))
	defer srv.Close()

	env := map[string]string{zampcontext.EnvBaseUrl: srv.URL, zampcontext.EnvAuthToken: token}
	if c.AmbientBaseURL != "" {
		env[zampcontext.EnvBaseUrl] = c.AmbientBaseURL
	}
	for k, v := range c.Env {
		env[k] = v
	}
	for _, k := range c.UnsetEnv {
		delete(env, k)
	}
	ctx := zampcontext.WithEnv(context.Background(), func(k string) string { return env[k] })

	var result any
	var callErr error
	exit := ztest.CaptureExit(func() { result, callErr = run(ctx, c.Call, srv.URL) })

	var want expectation
	dec := json.NewDecoder(bytes.NewReader(c.Expect))
	dec.UseNumber()
	if err := dec.Decode(&want); err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(c.Expect, &keys)
	_, want.HasRequests = keys["requests"]
	var problems []string
	if want.HasRequests {
		if len(got) != len(want.Requests) {
			var paths []string
			for _, g := range got {
				paths = append(paths, g.method+" "+g.path)
			}
			problems = append(problems, fmt.Sprintf("got %d requests, want %d: %v", len(got), len(want.Requests), paths))
		}
		for i := 0; i < len(got) && i < len(want.Requests); i++ {
			g, w := got[i], want.Requests[i]
			if g.method != w.Method || g.path != w.Path {
				problems = append(problems, fmt.Sprintf("request %d: %s %s, want %s %s", i, g.method, g.path, w.Method, w.Path))
			}
			for k, v := range w.Headers {
				if g.header.Get(k) != v {
					problems = append(problems, fmt.Sprintf("request %d header %s = %q, want %q", i, k, g.header.Get(k), v))
				}
			}
			for _, k := range w.AbsentHeaders {
				if _, ok := g.header[http.CanonicalHeaderKey(k)]; ok {
					problems = append(problems, fmt.Sprintf("request %d sent header %s", i, k))
				}
			}
			if w.Body != nil {
				match(parse(w.Body), parse(g.body), fmt.Sprintf("request %d body", i), &problems)
			}
		}
	}
	switch {
	case want.ExitCode != nil:
		if !exit.Exited || exit.Code != *want.ExitCode {
			problems = append(problems, fmt.Sprintf("exit %v code %d, want %d", exit.Exited, exit.Code, *want.ExitCode))
		}
	case exit.Exited:
		problems = append(problems, fmt.Sprintf("exited with %d", exit.Code))
	}
	var markers []string
	for _, line := range strings.Split(exit.Stdout, "\n") {
		if strings.HasPrefix(line, markerPrefix) {
			markers = append(markers, line)
		}
	}
	markersOK := len(markers) == len(want.StdoutMarkers)
	for i := 0; markersOK && i < len(markers); i++ {
		markersOK = regexp.MustCompile(`^(?:` + want.StdoutMarkers[i] + `)$`).MatchString(markers[i])
	}
	if !markersOK {
		problems = append(problems, fmt.Sprintf("stdout markers %q, want %q", markers, want.StdoutMarkers))
	}
	switch {
	case want.Error != nil:
		w := strings.ReplaceAll(*want.Error, "{base}", srv.URL)
		if callErr == nil {
			problems = append(problems, fmt.Sprintf("no error, want %q", w))
		} else if w != "<any>" && callErr.Error() != w {
			problems = append(problems, fmt.Sprintf("error: got %q, want %q", callErr.Error(), w))
		}
	case callErr != nil:
		problems = append(problems, fmt.Sprintf("unexpected error: %T: %v", callErr, callErr))
	case want.Result != nil && !exit.Exited:
		raw, err := pyjson.Marshal(result)
		if err != nil {
			problems = append(problems, "result does not encode: "+err.Error())
		} else {
			match(parse(want.Result), parse(raw), "result", &problems)
		}
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// parse reads JSON with numbers as their literal text, after writing it as Python would.
func parse(raw []byte) any {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if text, err := pyjson.Reformat(raw); err == nil {
		raw = []byte(text)
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "<unreadable: " + string(raw) + ">"
	}
	return v
}

func match(want, got any, path string, problems *[]string) {
	if want == "<any>" {
		return
	}
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			*problems = append(*problems, fmt.Sprintf("%s: got %#v, want an object", path, got))
			return
		}
		if !sameKeys(w, g) {
			*problems = append(*problems, fmt.Sprintf("%s: keys %v differ from %v", path, sortedKeys(g), sortedKeys(w)))
		}
		for k, v := range w {
			if gv, ok := g[k]; ok {
				match(v, gv, path+"."+k, problems)
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			*problems = append(*problems, fmt.Sprintf("%s: got %#v, want %#v", path, got, want))
			return
		}
		for i := range w {
			match(w[i], g[i], fmt.Sprintf("%s[%d]", path, i), problems)
		}
	default:
		if !reflect.DeepEqual(want, got) {
			*problems = append(*problems, fmt.Sprintf("%s: got %#v, want %#v", path, got, want))
		}
	}
}

func sameKeys(a, b map[string]any) bool {
	return reflect.DeepEqual(sortedKeys(a), sortedKeys(b))
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ── calls ─────────────────────────────────────────────────────────────────────────────────────

type call struct {
	Kind                string          `json:"kind"`
	Action              string          `json:"action"`
	Params              json.RawMessage `json:"params"`
	Mode                string          `json:"mode"`
	Summary             *string         `json:"summary"`
	StartToCloseSeconds *float64        `json:"start_to_close_seconds"`
	ExplicitCredentials *bool           `json:"explicit_credentials"`
	RetryPolicy         *struct {
		InitialIntervalSeconds float64 `json:"initial_interval_seconds"`
		MaximumAttempts        int     `json:"maximum_attempts"`
		MaximumIntervalSeconds float64 `json:"maximum_interval_seconds"`
		BackoffCoefficient     float64 `json:"backoff_coefficient"`
	} `json:"retry_policy"`
	Name          string `json:"name"`
	Go            goSQL  `json:"go"`
	ExpectedRows  *int   `json:"expected_rows"`
	MaxResultRows *int   `json:"max_result_rows"`
	Statements    []struct {
		Go           goSQL `json:"go"`
		ExpectedRows *int  `json:"expected_rows"`
	} `json:"statements"`
	IfExists string  `json:"if_exists"`
	PageSize int     `json:"page_size"`
	Key      *string `json:"key"`
}

type goSQL struct {
	SQL  string            `json:"sql"`
	Args []json.RawMessage `json:"args"`
	Name string            `json:"name"`
}

func (g goSQL) stmt() datasets.Stmt {
	st := datasets.Stmt{SQL: g.SQL}
	for _, a := range g.Args {
		st.Args = append(st.Args, a)
	}
	return st
}

func expectedRows(n *int) []datasets.Option {
	if n == nil {
		return nil
	}
	return []datasets.Option{datasets.ExpectedRows(*n)}
}

func projectDataset(d datasets.Dataset) any {
	cols := []string{}
	for _, c := range d.Columns {
		cols = append(cols, c.Name)
	}
	return map[string]any{"name": d.TableName, "columns": cols, "primary_key": d.PrimaryKey}
}

func run(ctx context.Context, raw json.RawMessage, baseURL string) (any, error) {
	var c call
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	switch c.Kind {
	case "action":
		var opts []actionexecutor.Option
		if c.ExplicitCredentials == nil || *c.ExplicitCredentials {
			opts = append(opts, actionexecutor.BaseUrl(baseURL), actionexecutor.AuthToken(token))
		}
		if c.Mode != "" {
			opts = append(opts, actionexecutor.WithExecutionMode(actionexecutor.ExecutionMode(c.Mode)))
		}
		if c.Summary != nil {
			opts = append(opts, actionexecutor.Summary(*c.Summary))
		}
		if c.StartToCloseSeconds != nil {
			opts = append(opts, actionexecutor.ActionStartToCloseTimeout(seconds(*c.StartToCloseSeconds)))
		}
		if p := c.RetryPolicy; p != nil {
			opts = append(opts, actionexecutor.ActionRetryPolicy(actionexecutor.RetryPolicy{InitialInterval: seconds(p.InitialIntervalSeconds),
				MaximumAttempts: p.MaximumAttempts, MaximumInterval: seconds(p.MaximumIntervalSeconds), BackoffCoefficient: p.BackoffCoefficient}))
		}
		return actionexecutor.ExecuteRaw(ctx, c.Action, c.Params, opts...)
	case "channel_context":
		if cc := zampcontext.ResolveChannelContext(ctx); cc != nil {
			return cc, nil
		}
		return nil, nil
	case "db_execute":
		opts := expectedRows(c.ExpectedRows)
		if c.MaxResultRows != nil {
			opts = append(opts, datasets.MaxResultRows(*c.MaxResultRows))
		}
		if c.Mode != "" {
			opts = append(opts, datasets.ExecutionMode(actionexecutor.ExecutionMode(c.Mode)))
		}
		return datasets.Execute(ctx, c.Go.stmt(), opts...)
	case "db_transaction":
		var opts []datasets.Option
		if c.MaxResultRows != nil {
			opts = append(opts, datasets.MaxResultRows(*c.MaxResultRows))
		}
		tx := datasets.Transaction(opts...)
		for _, st := range c.Statements {
			tx.Add(st.Go.stmt(), expectedRows(st.ExpectedRows)...)
		}
		err := tx.Commit(ctx)
		return tx.Results, err
	case "db_table":
		d, err := datasets.Table(ctx, c.Name)
		return projectDataset(d), err
	case "db_create":
		var opts []datasets.Option
		if c.IfExists != "" {
			opts = append(opts, datasets.IfExists(c.IfExists))
		}
		d, err := datasets.Create(ctx, c.Go.SQL, c.Go.Name, opts...)
		return projectDataset(d), err
	case "db_drop":
		return nil, datasets.Drop(ctx, c.Name)
	case "db_stream":
		pages := [][]datasets.Row{}
		opts := []datasets.Option{datasets.PageSize(c.PageSize)}
		if c.Key != nil {
			opts = append(opts, datasets.Key(*c.Key))
		}
		err := datasets.Stream(ctx, c.Go.stmt(), func(rows []datasets.Row) error { pages = append(pages, rows); return nil }, opts...)
		return pages, err
	}
	return nil, fmt.Errorf("unknown call kind %q", c.Kind)
}

func seconds(s float64) time.Duration { return time.Duration(math.Round(s * float64(time.Second))) }
