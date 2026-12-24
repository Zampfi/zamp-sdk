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
	"errors"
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
	"github.com/Zampfi/zamp-sdk/go/v2/checkpoint"
	"github.com/Zampfi/zamp-sdk/go/v2/db/datasets"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/logging"
	"github.com/Zampfi/zamp-sdk/go/v2/userinput"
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
	HomeFiles      map[string]string `json:"home_files"`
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
	Stderr        *string         `json:"stderr"`
	File          *wantFile       `json:"file"`
}

type wantFile struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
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
		env[zampcontext.EnvBaseUrl] = strings.ReplaceAll(c.AmbientBaseURL, "{base}", srv.URL)
	}
	for k, v := range c.Env {
		env[k] = v
	}
	for _, k := range c.UnsetEnv {
		delete(env, k)
	}
	ctx := zampcontext.WithEnv(context.Background(), func(k string) string { return env[k] })
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeHome(t, home, c.HomeFiles)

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
	captures := map[string]any{}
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
				match(parse(w.Body), parse(g.body), fmt.Sprintf("request %d body", i), captures, &problems)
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
	if want.Stderr != nil {
		if w := strings.ReplaceAll(*want.Stderr, "{base}", srv.URL); exit.Stderr != w {
			problems = append(problems, fmt.Sprintf("stderr %q, want %q", exit.Stderr, w))
		}
	}
	if want.File != nil {
		problems = append(problems, checkFile(*want.File, home)...)
	}
	switch {
	case want.Error != nil:
		w := strings.ReplaceAll(*want.Error, "{base}", srv.URL)
		if callErr == nil {
			problems = append(problems, fmt.Sprintf("no error, want %q", w))
		} else if w != "<any>" && !matchText(w, callErr.Error(), captures) {
			problems = append(problems, fmt.Sprintf("error: got %q, want %q", callErr.Error(), w))
		}
	case callErr != nil:
		problems = append(problems, fmt.Sprintf("unexpected error: %T: %v", callErr, callErr))
	case want.Result != nil && !exit.Exited:
		raw, err := pyjson.Marshal(result)
		if err != nil {
			problems = append(problems, "result does not encode: "+err.Error())
		} else {
			match(parse(want.Result), parse(raw), "result", captures, &problems)
		}
	}
	if stages := stagesOf(callErr); stages != nil && len(stages) != 1 {
		problems = append(problems, fmt.Sprintf("%v matches %d stages of a failed call, want one: %v", callErr, len(stages), stages))
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// stagesOf is the stages that a failed call matches with errors.Is, or nil when err is not one.
func stagesOf(err error) []error {
	var failure *actionexecutor.HttpClientError
	if !errors.As(err, &failure) {
		return nil
	}
	matched := []error{}
	for _, stage := range []error{actionexecutor.ErrValidation, actionexecutor.ErrMissingConfig, actionexecutor.ErrRequestFailed,
		actionexecutor.ErrInvalidResponse, actionexecutor.ErrActionFailed, actionexecutor.ErrActionTimeout} {
		if errors.Is(err, stage) {
			matched = append(matched, stage)
		}
	}
	return matched
}

func writeHome(t *testing.T, home string, files map[string]string) {
	for name, content := range files {
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func checkFile(want wantFile, home string) []string {
	path := filepath.Join(home, want.Path)
	if want.Content == nil {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			return []string{fmt.Sprintf("%s exists (%v)", want.Path, err)}
		}
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return []string{err.Error()}
	}
	if string(data) != *want.Content {
		return []string{fmt.Sprintf("%s: %q, want %q", want.Path, data, *want.Content)}
	}
	return nil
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

func match(want, got any, path string, captures map[string]any, problems *[]string) {
	if want == "<any>" {
		return
	}
	switch w := want.(type) {
	case string:
		if !matchText(w, got, captures) {
			*problems = append(*problems, fmt.Sprintf("%s: got %#v, want %q", path, got, w))
		}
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
				match(v, gv, path+"."+k, captures, problems)
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			*problems = append(*problems, fmt.Sprintf("%s: got %#v, want %#v", path, got, want))
			return
		}
		for i := range w {
			match(w[i], g[i], fmt.Sprintf("%s[%d]", path, i), captures, problems)
		}
	default:
		if !reflect.DeepEqual(want, got) {
			*problems = append(*problems, fmt.Sprintf("%s: got %#v, want %#v", path, got, want))
		}
	}
}

// matchText matches a placeholder ("<re:REGEX>", "<as:NAME>") or plain text.
func matchText(want string, got any, captures map[string]any) bool {
	if pattern, ok := strings.CutPrefix(want, "<re:"); ok {
		text, isText := got.(string)
		return isText && regexp.MustCompile(`^(?:`+strings.TrimSuffix(pattern, ">")+`)$`).MatchString(text)
	}
	if strings.HasPrefix(want, "<as:") {
		first, seen := captures[want]
		if !seen {
			captures[want] = got
		}
		return !seen || reflect.DeepEqual(first, got)
	}
	return got == want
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
	LogAction           *bool           `json:"log_action"`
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
	IfExists  string  `json:"if_exists"`
	PageSize  int     `json:"page_size"`
	Key       *string `json:"key"`
	Configure *struct {
		Level          *logging.LogLevel `json:"level"`
		Enabled        *bool             `json:"enabled"`
		AutoActionLogs *bool             `json:"auto_action_logs"`
	} `json:"configure"`
	BindLoggingConfig json.RawMessage `json:"bind_logging_config"` // null is a call with nil

	Argv           []string          `json:"argv"`
	IntoObject     bool              `json:"into_object_with_id"`
	Fn             string            `json:"fn"`
	Content        json.RawMessage   `json:"content"`
	Block          json.RawMessage   `json:"block"`
	Level          *logging.LogLevel `json:"level"`
	DisplayTitle   *string           `json:"display_title"`
	Input          json.RawMessage   `json:"input"`
	ID             string            `json:"id"`
	Questions      []question        `json:"questions"`
	PostAction     *postAction       `json:"post_action"`
	Value          string            `json:"value"`
	Index          int               `json:"index"`
	WorkflowParams map[string]any    `json:"workflow_params"`
	Ops            []checkpointOp    `json:"ops"`
}

type question struct {
	Builder  string                  `json:"builder"`
	Question string                  `json:"question"`
	Options  []userinput.InputOption `json:"options"`
	FilePath *string                 `json:"file_path"`
}

type postAction struct {
	Builder           string         `json:"builder"`
	Flags             []string       `json:"flags"`
	Command           []string       `json:"command"`
	Cwd               *string        `json:"cwd"`
	WorkflowName      string         `json:"workflow_name"`
	CodeDirectoryPath string         `json:"code_directory_path"`
	WorkflowParams    map[string]any `json:"workflow_params"`
}

type checkpointOp struct {
	Op    string          `json:"op"`
	Step  string          `json:"step"`
	Value json.RawMessage `json:"value"`
	Error string          `json:"error"`

	Steps map[string]json.RawMessage `json:"steps"`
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

func (c call) configureLogging(ctx context.Context) (context.Context, error) {
	if c.BindLoggingConfig != nil {
		var config *logging.LoggingConfig
		if err := json.Unmarshal(c.BindLoggingConfig, &config); err != nil {
			return ctx, err
		}
		ctx = logging.BindLoggingConfig(ctx, config)
	}
	if c.Configure == nil {
		return ctx, nil
	}
	if on := c.Configure.AutoActionLogs; on != nil {
		ctx = logging.ConfigureAutoActionLogs(ctx, *on)
	}
	var opts []logging.ConfigureOption
	if level := c.Configure.Level; level != nil {
		opts = append(opts, logging.Level(*level))
	}
	if enabled := c.Configure.Enabled; enabled != nil {
		opts = append(opts, logging.Enabled(*enabled))
	}
	return logging.ConfigureLogging(ctx, opts...)
}

// orNone is an empty text as Python's None, which Go's methods give as "".
func orNone(text string) any {
	if text == "" {
		return nil
	}
	return text
}

func projectEmit(r logging.EmitLogResult) any {
	return map[string]any{"ok": r.Ok, "error": orNone(r.Error)}
}

func emitLine(ctx context.Context, fn, content string) logging.EmitLogResult {
	return map[string]func(context.Context, string) logging.EmitLogResult{
		"text": logging.EmitText, "info": logging.EmitInfo, "debug": logging.EmitDebug, "error": logging.EmitError,
	}[fn](ctx, content)
}

func emitLog(ctx context.Context, raw json.RawMessage, level *logging.LogLevel) (any, error) {
	if pyjson.IsNull(raw) {
		return projectEmit(logging.EmitLog(ctx, nil)), nil
	}
	var kind struct{ Type logging.ContentBlockType }
	if err := json.Unmarshal(raw, &kind); err != nil {
		return nil, err
	}
	block := map[logging.ContentBlockType]logging.ContentBlock{
		logging.ContentBlockTypeText:       &logging.TextContentBlock{},
		logging.ContentBlockTypeToolUse:    &logging.ToolUseContentBlock{},
		logging.ContentBlockTypeToolResult: &logging.ToolResultContentBlock{},
	}[kind.Type]
	if err := json.Unmarshal(raw, block); err != nil {
		return nil, err
	}
	var opts []logging.LevelOption
	if level != nil {
		opts = append(opts, logging.Level(*level))
	}
	return projectEmit(logging.EmitLog(ctx, block, opts...)), nil
}

func (q question) build() (userinput.Request, error) {
	var opts []userinput.QuestionOption
	if q.FilePath != nil {
		opts = append(opts, userinput.FilePath(*q.FilePath))
	}
	switch q.Builder {
	case "text_input":
		return userinput.TextInput(q.Question, opts...)
	case "select_one":
		return userinput.SelectOne(q.Question, q.Options, opts...)
	case "multiple_choice":
		return userinput.MultipleChoice(q.Question, q.Options, opts...)
	}
	return nil, fmt.Errorf("unknown question builder %q", q.Builder)
}

func (p postAction) build() userinput.PostAction {
	if p.Builder == "resume_script" {
		var opts []userinput.ResumeOption
		if p.Command != nil {
			opts = append(opts, userinput.Command(p.Command...))
		}
		if p.Cwd != nil {
			opts = append(opts, userinput.Cwd(*p.Cwd))
		}
		return userinput.ResumeScript(p.Flags, opts...)
	}
	return userinput.RunWorkflow(p.WorkflowName, p.CodeDirectoryPath, userinput.WorkflowParams(p.WorkflowParams))
}

func (c call) askUser(ctx context.Context) error {
	var questions []userinput.Request
	for _, q := range c.Questions {
		request, err := q.build()
		if err != nil {
			return err
		}
		questions = append(questions, request)
	}
	if c.Argv != nil {
		args := os.Args
		defer func() { os.Args = args }()
		os.Args = append([]string{"program"}, c.Argv...)
	}
	var opts []userinput.RequestOption
	if c.PostAction != nil {
		opts = append(opts, userinput.WithPostAction(c.PostAction.build()))
	}
	if c.Kind == "user_input_phase" {
		return userinput.RequestUserInputForPhase(ctx, questions, opts...)
	}
	userinput.RequestUserInput(ctx, questions, opts...)
	return errors.New("RequestUserInput returned")
}

func projectAnswer(answer *userinput.UserInputResponse, err error) (any, error) {
	if answer == nil {
		return nil, err
	}
	return answer, err
}

func readAnswer(value string, index int) (any, error) {
	answer, err := userinput.ParseUserInput(value)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"selected_option": orNone(answer.SelectedOptionFor(index)), "selected_options": answer.SelectedOptionsFor(index),
		"text": orNone(answer.TextFor(index)), "files": answer.FilesFor(index), "file_paths": answer.FilePathsFor(index),
	}, nil
}

// onceEachOnItsOwn saves each step at the same time, through a checkpoint of its own for the same run.
func onceEachOnItsOwn(ctx context.Context, steps map[string]json.RawMessage, opts []checkpoint.Option) error {
	failed := make(chan error, len(steps))
	for step, value := range steps {
		go func(step string, value json.RawMessage) {
			cp, err := checkpoint.NewCheckpoint(ctx, opts...)
			if err == nil {
				_, err = checkpoint.Once(ctx, cp, step, func(context.Context) (any, error) { return value, nil })
			}
			failed <- err
		}(step, value)
	}
	var err error
	for range steps {
		err = errors.Join(err, <-failed)
	}
	return err
}

func runCheckpoint(ctx context.Context, key *string, ops []checkpointOp) (any, error) {
	var opts []checkpoint.Option
	if key != nil {
		opts = append(opts, checkpoint.Key(*key))
	}
	cp, err := checkpoint.NewCheckpoint(ctx, opts...)
	results := []any{}
	for _, op := range ops {
		if err != nil {
			return nil, err
		}
		var result any
		switch op.Op {
		case "reopen":
			cp, err = checkpoint.NewCheckpoint(ctx, opts...)
			continue
		case "clear":
			err = cp.Clear()
			continue
		case "once_not_json":
			_, err = checkpoint.Once(ctx, cp, op.Step, func(context.Context) (func(), error) { return func() {}, nil })
			continue
		case "once_each_on_its_own":
			err = onceEachOnItsOwn(ctx, op.Steps, opts)
			continue
		case "value":
			result, err = checkpoint.Value(cp, op.Step, func() any { return op.Value })
		case "once":
			result, err = checkpoint.Once(ctx, cp, op.Step, func(context.Context) (any, error) { return op.Value, nil })
		case "once_error":
			_, failed := checkpoint.Once(ctx, cp, op.Step, func(context.Context) (any, error) { return nil, errors.New(op.Error) })
			result = map[string]any{"error": fmt.Sprint(failed)}
		}
		results = append(results, result)
	}
	return results, err
}

func run(ctx context.Context, raw json.RawMessage, baseURL string) (any, error) {
	var c call
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	ctx, err := c.configureLogging(ctx)
	if err != nil {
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
		if c.LogAction != nil {
			opts = append(opts, actionexecutor.LogAction(*c.LogAction))
		}
		if c.IntoObject {
			var out struct {
				ID int `json:"id"`
			}
			err := actionexecutor.Execute(ctx, c.Action, c.Params, &out, opts...)
			return out, err
		}
		return actionexecutor.ExecuteRaw(ctx, c.Action, c.Params, opts...)
	case "emit":
		var content string
		if err := json.Unmarshal(c.Content, &content); err != nil {
			return nil, err
		}
		return projectEmit(emitLine(ctx, c.Fn, content)), nil
	case "emit_log":
		return emitLog(ctx, c.Block, c.Level)
	case "emit_tool_use":
		opts := []logging.ToolUseOption{logging.Id(c.ID), logging.Input(c.Input)}
		if c.DisplayTitle != nil {
			opts = append(opts, logging.DisplayTitle(*c.DisplayTitle))
		}
		return logging.EmitToolUse(ctx, c.Name, opts...), nil
	case "emit_tool_result":
		var opts []logging.ToolResultOption
		if c.Name != "" {
			opts = append(opts, logging.Name(c.Name))
		}
		return projectEmit(logging.EmitToolResult(ctx, c.ID, c.Content, opts...)), nil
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
	case "user_input_script", "user_input_phase":
		return nil, c.askUser(ctx)
	case "parse_user_input":
		return projectAnswer(userinput.ParseUserInput(c.Value))
	case "user_input_from":
		return projectAnswer(userinput.UserInputFrom(c.WorkflowParams))
	case "user_input_reading":
		return readAnswer(c.Value, c.Index)
	case "checkpoint":
		return runCheckpoint(ctx, c.Key, c.Ops)
	}
	return nil, fmt.Errorf("unknown call kind %q", c.Kind)
}

func seconds(s float64) time.Duration { return time.Duration(math.Round(s * float64(time.Second))) }
