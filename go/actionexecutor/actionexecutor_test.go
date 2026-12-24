package actionexecutor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/executor"
	"github.com/Zampfi/zamp-sdk/go/v2/logging"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
	"github.com/Zampfi/zamp-sdk/go/v2/ztest"
)

func channelEnv(p *ztest.Platform) {
	p.Env[zampcontext.EnvChannelType] = "conversation"
	p.Env[zampcontext.EnvChannelId] = "6f9619ff-8b86-d011-b42d-00c04fc964ff"
	p.Env[zampcontext.EnvStreamingId] = "s1"
	p.Env[zampcontext.EnvMessageId] = "m1"
	p.Env[zampcontext.EnvToolCallId] = "tc1"
	p.Env[zampcontext.EnvRunId] = "r1"
}

func TestInlineAndDurable(t *testing.T) {
	p := ztest.New(t)
	p.Handle("echo", func(r ztest.Request) ztest.Reply { return ztest.OK(r.Params) })
	ctx := p.Context(context.Background())
	var out map[string]any
	if err := actionexecutor.Execute(ctx, "echo", map[string]int{"x": 1}, &out, actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline)); err != nil || out["x"].(json.Number) != "1" {
		t.Fatalf("inline: %v %v", out, err)
	}
	raw, err := actionexecutor.ExecuteRaw(ctx, "echo", nil, actionexecutor.Summary("S"), actionexecutor.ActionStartToCloseTimeout(5*time.Second))
	if err != nil || string(raw) != "{}" {
		t.Fatalf("durable: %s %v", raw, err)
	}
	reqs := p.Requests()
	if len(reqs) != 3 || reqs[2].Method != "GET" || reqs[2].Path != "/actions/act-2" {
		t.Fatalf("requests %+v", reqs)
	}
	body := string(reqs[1].Raw)
	for _, want := range []string{`"summary": "S"`, `"start_to_close_timeout_seconds": 5.0`, `"retry_policy": {"initial_interval": "PT30S", "maximum_attempts": 3, "maximum_interval": "PT15M", "backoff_coefficient": 1.5}`, `"params": {}`} {
		if !strings.Contains(body, want) {
			t.Errorf("body %s lacks %s", body, want)
		}
	}
	if strings.Contains(body, "execution_mode") || strings.Contains(string(reqs[0].Raw), `"execution_mode": "INLINE"`) == false {
		t.Errorf("execution_mode sent wrong: %s / %s", reqs[0].Raw, body)
	}
}

func TestErrors(t *testing.T) {
	p := ztest.New(t)
	p.Handle("bad", func(ztest.Request) ztest.Reply { return ztest.HTTPError(422, " INLINE is off ") })
	p.Handle("fails", func(ztest.Request) ztest.Reply { return ztest.Failed("boom") })
	p.Handle("nulls", func(ztest.Request) ztest.Reply {
		return ztest.Reply{HTTPStatus: 200, Body: map[string]any{"status": "TIMED_OUT", "error": nil}}
	})
	ctx := p.Context(context.Background())
	_, err := actionexecutor.ExecuteRaw(ctx, "bad", nil, actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline))
	var pe *actionexecutor.HttpClientError
	if !errors.As(err, &pe) || pe.StatusCode != 422 || err.Error() != "HTTP 422 from "+p.Server.URL+"/actions: INLINE is off" {
		t.Errorf("4xx: %v", err)
	}
	if _, err = actionexecutor.ExecuteRaw(ctx, "fails", nil); err == nil || err.Error() != "boom" {
		t.Errorf("failed: %v", err)
	}
	if _, err = actionexecutor.ExecuteRaw(ctx, "nulls", nil); err == nil || err.Error() != "Action act-3 TIMED_OUT: no reason given" {
		t.Errorf("null error: %v", err)
	}
	delete(p.Env, zampcontext.EnvAuthToken)
	if _, err = actionexecutor.ExecuteRaw(ctx, "fails", nil); err == nil || err.Error() != "'ZAMP_AUTH_TOKEN'" {
		t.Errorf("missing token: %v", err)
	}
	if _, err = actionexecutor.ExecuteRaw(ctx, "fails", nil, actionexecutor.ActionStartToCloseTimeout(0)); err == nil || !strings.Contains(err.Error(), "must be positive") {
		t.Errorf("start to close: %v", err)
	}
	p.Env[zampcontext.EnvExecutionHost] = "actions_hub"
	if _, err = actionexecutor.ExecuteRaw(ctx, "fails", nil, actionexecutor.AuthToken(ztest.Token)); err == nil || !strings.Contains(err.Error(), "API host only") {
		t.Errorf("host: %v", err)
	}
}

// Every failed call says at which stage it failed: it matches one of the six errors, and one only.
func TestAFailedCallMatchesTheErrorOfItsStage(t *testing.T) {
	stages := []error{actionexecutor.ErrValidation, actionexecutor.ErrMissingConfig, actionexecutor.ErrRequestFailed,
		actionexecutor.ErrInvalidResponse, actionexecutor.ErrActionFailed, actionexecutor.ErrActionTimeout}
	inline := actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline)
	answer := func(body any) *ztest.Reply { return &ztest.Reply{Body: body} }
	refused, failed := ztest.HTTPError(422, "bad params"), ztest.Failed("boom")
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for name, c := range map[string]struct {
		params any
		env    map[string]string
		opts   []actionexecutor.Option
		reply  *ztest.Reply // nil: no answer in time
		want   error
		kind   string
	}{
		"params that are a list":       {params: []int{1}, want: actionexecutor.ErrValidation, kind: actionexecutor.KindValueError},
		"params that JSON cannot hold": {params: map[string]any{"f": func() {}}, want: actionexecutor.ErrValidation, kind: actionexecutor.KindValueError},
		"an unknown mode":              {opts: []actionexecutor.Option{actionexecutor.WithExecutionMode("inline")}, want: actionexecutor.ErrValidation, kind: actionexecutor.KindValueError},
		"a timeout of zero":            {opts: []actionexecutor.Option{actionexecutor.ActionStartToCloseTimeout(0)}, want: actionexecutor.ErrValidation, kind: actionexecutor.KindValueError},
		"a retry policy JSON cannot hold": {opts: []actionexecutor.Option{actionexecutor.ActionRetryPolicy(actionexecutor.RetryPolicy{BackoffCoefficient: math.NaN()})},
			want: actionexecutor.ErrValidation, kind: actionexecutor.KindHttpClientError},
		"a base URL that is none": {opts: []actionexecutor.Option{actionexecutor.BaseUrl("http://[")}, want: actionexecutor.ErrValidation, kind: actionexecutor.KindHttpClientError},
		"another host":            {env: map[string]string{zampcontext.EnvExecutionHost: "actions_hub"}, want: actionexecutor.ErrValidation, kind: actionexecutor.KindValueError},
		"an unknown host":         {env: map[string]string{zampcontext.EnvExecutionHost: "mars"}, want: actionexecutor.ErrValidation, kind: actionexecutor.KindValueError},

		"no base URL": {env: map[string]string{zampcontext.EnvBaseUrl: ""}, want: actionexecutor.ErrMissingConfig, kind: actionexecutor.KindKeyError},
		"no token":    {env: map[string]string{zampcontext.EnvAuthToken: ""}, want: actionexecutor.ErrMissingConfig, kind: actionexecutor.KindKeyError},

		"a 422":             {reply: &refused, want: actionexecutor.ErrRequestFailed, kind: actionexecutor.KindHttpClientError},
		"nobody listening":  {opts: []actionexecutor.Option{actionexecutor.BaseUrl(closed.URL)}, want: actionexecutor.ErrRequestFailed, kind: actionexecutor.KindHttpClientError},
		"no answer in time": {want: actionexecutor.ErrRequestFailed, kind: actionexecutor.KindHttpClientError},

		"not an object":              {opts: []actionexecutor.Option{inline}, reply: answer("text"), want: actionexecutor.ErrInvalidResponse, kind: actionexecutor.KindHttpClientError},
		"no id":                      {opts: []actionexecutor.Option{inline}, reply: answer(map[string]any{"result": 1}), want: actionexecutor.ErrInvalidResponse, kind: actionexecutor.KindKeyError},
		"no status":                  {opts: []actionexecutor.Option{inline}, reply: answer(map[string]any{"id": "a1"}), want: actionexecutor.ErrInvalidResponse, kind: actionexecutor.KindKeyError},
		"an unknown status":          {reply: answer(map[string]any{"status": "WEIRD"}), want: actionexecutor.ErrInvalidResponse, kind: actionexecutor.KindRuntimeError},
		"approval with no policy id": {reply: answer(map[string]any{"status": "APPROVAL_REQUIRED"}), want: actionexecutor.ErrInvalidResponse, kind: actionexecutor.KindRuntimeError},

		"the platform's error text":   {reply: &failed, want: actionexecutor.ErrActionFailed, kind: actionexecutor.KindHttpClientError},
		"FAILED without a reason":     {reply: answer(map[string]any{"status": "FAILED", "error": nil}), want: actionexecutor.ErrActionFailed, kind: actionexecutor.KindRuntimeError},
		"TIMED_OUT at the platform":   {reply: answer(map[string]any{"status": "TIMED_OUT"}), want: actionexecutor.ErrActionFailed, kind: actionexecutor.KindRuntimeError},
		"still running after an hour": {reply: answer(map[string]any{"status": "RUNNING"}), want: actionexecutor.ErrActionTimeout, kind: actionexecutor.KindTimeoutError},
	} {
		t.Run(name, func(t *testing.T) {
			p := ztest.New(t)
			release := make(chan struct{})
			defer close(release)
			p.Handle("act", func(ztest.Request) ztest.Reply {
				if c.reply == nil {
					<-release
					return ztest.OK(nil)
				}
				return *c.reply
			})
			if c.reply == nil {
				defer executor.SetRequestTimeout(func(time.Duration) time.Duration { return 50 * time.Millisecond })()
			}
			for key, value := range c.env {
				p.Env[key] = value
			}
			_, err := actionexecutor.ExecuteRaw(p.Context(context.Background()), "act", c.params, c.opts...)
			var failure *actionexecutor.HttpClientError
			if !errors.As(err, &failure) || failure.Kind != c.kind {
				t.Fatalf("got %#v", err)
			}
			for _, stage := range stages {
				if errors.Is(err, stage) != (stage == c.want) {
					t.Errorf("%v: errors.Is(err, %q) is %v", err, stage, stage != c.want)
				}
			}
			if nothingSent := c.want == actionexecutor.ErrValidation || c.want == actionexecutor.ErrMissingConfig; nothingSent && len(p.Requests()) != 0 {
				t.Errorf("%v after %d requests", err, len(p.Requests()))
			}
		})
	}
}

func TestAmbientHeadersOnlyToTheRunsDeployment(t *testing.T) {
	p := ztest.New(t)
	p.Handle("a", func(ztest.Request) ztest.Reply { return ztest.OK(nil) })
	p.Env[zampcontext.EnvBranchId] = "b1"
	p.Env[zampcontext.EnvMockCaseId] = "mc"
	ctx := p.Context(context.Background())
	if _, err := actionexecutor.ExecuteRaw(ctx, "a", nil, actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline)); err != nil {
		t.Fatal(err)
	}
	if _, err := actionexecutor.ExecuteRaw(ctx, "a", nil, actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline), actionexecutor.BaseUrl(p.Server.URL+"/")); err != nil {
		t.Fatal(err)
	}
	p.Env[zampcontext.EnvBaseUrl] = "https://elsewhere.invalid"
	if _, err := actionexecutor.ExecuteRaw(ctx, "a", nil, actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline), actionexecutor.BaseUrl(p.Server.URL)); err != nil {
		t.Fatal(err)
	}
	reqs := p.Requests()
	for i, want := range []string{"b1", "b1", ""} {
		if got := reqs[i].Header.Get("X-BRANCH-ID"); got != want {
			t.Errorf("request %d branch %q want %q", i, got, want)
		}
	}
	if reqs[0].Header.Get("X-MOCK-CASE-ID") != "mc" {
		t.Error("mock case header missing")
	}
}

// contents is what each log block sent so far shows: a tool_use's title, a tool_result's text.
func contents(p *ztest.Platform) []string {
	var out []string
	for _, r := range p.Requests() {
		if block, ok := r.Params["block"].(map[string]any); ok && block["type"] == "tool_use" {
			out = append(out, fmt.Sprint("open ", block["display_title"]))
		} else if ok {
			out = append(out, fmt.Sprint("close ", block["content"]))
		}
	}
	return out
}

func TestApprovalHaltsWithTheMarkerAndClosesTheBlock(t *testing.T) {
	p := ztest.New(t)
	channelEnv(p)
	p.Env[zampcontext.EnvAutoActionLogs] = "true"
	p.Handle("emit_log", func(ztest.Request) ztest.Reply { return ztest.OK(nil) })
	p.Handle("pay", func(ztest.Request) ztest.Reply {
		return ztest.Reply{HTTPStatus: 200, Body: map[string]any{"status": "APPROVAL_REQUIRED", "policy_result_id": "pr-1", "error": nil}}
	})
	ctx := p.Context(context.Background())
	exit := ztest.CaptureExit(func() {
		_, _ = actionexecutor.ExecuteRaw(ctx, "pay", map[string]any{"amount": 5}, actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline))
	})
	if !exit.Exited || exit.Code != 43 || exit.Stdout != `__ZAMP_SDK_TOOL_APPROVAL__ {"policy_result_id": "pr-1", "action_name": "pay"}`+"\n" {
		t.Fatalf("exit %+v", exit)
	}
	if got := strings.Join(contents(p), ", "); got != "open <nil>, close Waiting for approval" {
		t.Fatalf("blocks: %s", got)
	}
}

func TestLogActionAndTheRunsSetting(t *testing.T) {
	const shown = "open Listing, close 7"
	for name, c := range map[string]struct {
		setting string
		opts    []actionexecutor.Option
		want    string
	}{
		"off by default":   {"", nil, ""},
		"on for the run":   {"true", nil, shown},
		"on for this call": {"", []actionexecutor.Option{actionexecutor.LogAction(true)}, shown},
		"off for the call": {"true", []actionexecutor.Option{actionexecutor.LogAction(false)}, ""},
		"another token":    {"true", []actionexecutor.Option{actionexecutor.AuthToken("other"), actionexecutor.LogAction(true)}, ""},
	} {
		p := ztest.New(t)
		channelEnv(p)
		p.Env[zampcontext.EnvAutoActionLogs] = c.setting
		p.Handle("emit_log", func(ztest.Request) ztest.Reply { return ztest.OK(nil) })
		p.Handle("list", func(ztest.Request) ztest.Reply { return ztest.OK(7) })
		_, _ = actionexecutor.ExecuteRaw(p.Context(context.Background()), "list", nil, append(c.opts, actionexecutor.Summary("Listing"))...)
		if got := strings.Join(contents(p), ", "); got != c.want {
			t.Errorf("%s: blocks %q, want %q", name, got, c.want)
		}
	}
}

func TestAResultThatDoesNotFitClosesTheBlockAsFailed(t *testing.T) {
	p := ztest.New(t)
	channelEnv(p)
	p.Handle("emit_log", func(ztest.Request) ztest.Reply { return ztest.OK(nil) })
	p.Handle("list", func(ztest.Request) ztest.Reply { return ztest.OK("not an object") })
	var out struct{ ID int }
	err := actionexecutor.Execute(p.Context(context.Background()), "list", nil, &out, actionexecutor.LogAction(true))
	if err == nil || !strings.HasPrefix(err.Error(), "decoding the result of list: ") {
		t.Fatalf("got %v", err)
	}
	if got := strings.Join(contents(p), ", "); got != "open <nil>, close FAILED: "+err.Error() {
		t.Errorf("blocks: %s", got)
	}
}

// The action goes on at the platform, so its block stays open, as Python's does when the task that
// waits for the action is cancelled.
func TestACancelledCallLeavesItsBlockOpen(t *testing.T) {
	p := ztest.New(t)
	channelEnv(p)
	ctx, cancel := context.WithCancel(p.Context(context.Background()))
	defer cancel()
	p.Handle("emit_log", func(ztest.Request) ztest.Reply { return ztest.OK(nil) })
	p.Handle("slow", func(ztest.Request) ztest.Reply { cancel(); return ztest.OK(nil) })
	if _, err := actionexecutor.ExecuteRaw(ctx, "slow", nil, actionexecutor.LogAction(true)); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if got := strings.Join(contents(p), ", "); got != "open <nil>" {
		t.Errorf("blocks: %s", got)
	}
}

// Calls at the same time each get a pair of their own: the id that opens a block closes it.
func TestParallelCallsEachGetTheirOwnBlock(t *testing.T) {
	p := ztest.New(t)
	channelEnv(p)
	p.Handle("emit_log", func(ztest.Request) ztest.Reply { return ztest.OK(nil) })
	p.Handle("echo", func(r ztest.Request) ztest.Reply { return ztest.OK(r.Params["i"]) })
	ctx := logging.ConfigureAutoActionLogs(p.Context(context.Background()), true)
	var calls sync.WaitGroup
	for i := 0; i < 4; i++ {
		calls.Add(1)
		go func(i int) {
			defer calls.Done()
			if err := actionexecutor.Execute(ctx, "echo", map[string]int{"i": i}, nil, actionexecutor.Summary(fmt.Sprint(i))); err != nil {
				t.Error(err)
			}
		}(i)
	}
	calls.Wait()
	titles, closed := map[any]any{}, 0
	for _, r := range p.Requests() {
		block, ok := r.Params["block"].(map[string]any)
		switch {
		case ok && block["type"] == "tool_use":
			titles[block["id"]] = block["display_title"]
		case ok:
			closed++
			if titles[block["id"]] != block["content"] {
				t.Errorf("block %v opened as %v and closed with %v", block["id"], titles[block["id"]], block["content"])
			}
		}
	}
	if len(titles) != 4 || closed != 4 {
		t.Errorf("%d opened, %d closed", len(titles), closed)
	}
}

func TestRetryPolicyAndDurations(t *testing.T) {
	cases := map[time.Duration]string{30 * time.Second: "PT30S", 15 * time.Minute: "PT15M", 90 * time.Second: "PT1M30S",
		24 * time.Hour: "P1D", 24*time.Hour + 3*time.Second: "P1DT3S", 1500 * time.Millisecond: "PT1.5S", 0: "PT0S",
		2*time.Hour + 250*time.Millisecond: "PT2H0.25S", -1500 * time.Millisecond: "-PT1.5S",
		// pydantic counts a year as 365 days and writes it.
		364 * 24 * time.Hour: "P364D", 365 * 24 * time.Hour: "P1Y", 533 * 24 * time.Hour: "P1Y168D",
		800*24*time.Hour + 5*time.Second: "P2Y70DT5S", -(24*time.Hour - 5*time.Second): "-PT23H59M55S"}
	for d, want := range cases {
		if got := executor.ISODuration(d); got != want {
			t.Errorf("%v: %s want %s", d, got, want)
		}
	}
	b, _ := json.Marshal(actionexecutor.RetryPolicy{InitialInterval: time.Second, MaximumAttempts: 1, MaximumInterval: time.Minute, BackoffCoefficient: 2})
	if string(b) != `{"initial_interval":"PT1S","maximum_attempts":1,"maximum_interval":"PT1M","backoff_coefficient":2.0}` {
		t.Errorf("policy %s", b)
	}
}

func TestAnUnknownExecutionModeIsRefused(t *testing.T) {
	p := ztest.New(t)
	sent := 0
	p.Handle("act", func(ztest.Request) ztest.Reply { sent++; return ztest.OK(map[string]any{}) })
	ctx := p.Context(context.Background())
	_, err := actionexecutor.ExecuteRaw(ctx, "act", nil, actionexecutor.WithExecutionMode("inline"))
	var pe *actionexecutor.HttpClientError
	if !errors.As(err, &pe) || pe.Kind != actionexecutor.KindValueError || !strings.Contains(err.Error(), `not "inline"`) {
		t.Fatalf("a misspelt mode must be refused, got %v", err)
	}
	if sent != 0 {
		t.Fatalf("a refused call must send nothing, sent %d", sent)
	}
}

// The result goes into a pointer. Anything else is refused before the action runs: found after
// it, the action would have run for nothing.
func TestAResultThatCannotBeFilledIsRefusedBeforeTheCall(t *testing.T) {
	p := ztest.New(t)
	p.Handle("x", func(ztest.Request) ztest.Reply { return ztest.OK(map[string]any{"n": 1}) })
	ctx := p.Context(context.Background())
	var nilPointer *struct{ N int }
	for _, out := range []any{struct{ N int }{}, map[string]any{}, nilPointer} {
		err := actionexecutor.Execute(ctx, "x", nil, out)
		var pe *actionexecutor.HttpClientError
		if !errors.As(err, &pe) || pe.Kind != actionexecutor.KindValueError || len(p.Requests()) != 0 {
			t.Fatalf("%T: got %v after %d requests", out, err, len(p.Requests()))
		}
	}
	if err := actionexecutor.Execute(ctx, "x", nil, nil); err != nil || len(p.Calls()) != 1 {
		t.Fatalf("a nil out drops the result: %v", err)
	}
}

// Params are a JSON object, as in Python (a dict). Go also takes nil for "no params".
func TestParamsMustBeAnObject(t *testing.T) {
	p := ztest.New(t)
	p.Handle("x", func(ztest.Request) ztest.Reply { return ztest.OK(nil) })
	ctx := p.Context(context.Background())
	for _, params := range []any{[]int{1, 2}, "text", 5, json.RawMessage(`[1]`)} {
		_, err := actionexecutor.ExecuteRaw(ctx, "x", params)
		var pe *actionexecutor.HttpClientError
		if !errors.As(err, &pe) || pe.Kind != actionexecutor.KindValueError || len(p.Requests()) != 0 {
			t.Fatalf("%T: got %v after %d requests", params, err, len(p.Requests()))
		}
	}
	var noMap map[string]any
	for _, params := range []any{nil, noMap, map[string]any{"a": 1}, struct{ A int }{1}, json.RawMessage(` {"a": 1}`)} {
		if _, err := actionexecutor.ExecuteRaw(ctx, "x", params, actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline)); err != nil {
			t.Fatalf("%T: %v", params, err)
		}
	}
	if r, _ := p.Last("x"); len(p.Calls()) != 5 || r.Params["a"] == nil {
		t.Fatalf("calls %v, last params %v", p.Calls(), r.Params)
	}
}

// The stub refuses a durable call the way the platform does: on the POST, before any action
// exists. An error while polling names the action it was polling, so the two can be told apart.
func TestARefusedCallAndAFailedPollAreToldApart(t *testing.T) {
	p := ztest.New(t)
	p.Handle("refused", func(ztest.Request) ztest.Reply { return ztest.HTTPError(422, "bad params") })
	ctx := p.Context(context.Background())
	_, err := actionexecutor.ExecuteRaw(ctx, "refused", nil)
	var pe *actionexecutor.HttpClientError
	if !errors.As(err, &pe) || pe.StatusCode != 422 || pe.ActionId != "" || !strings.HasSuffix(err.Error(), "/actions: bad params") {
		t.Fatalf("a refused POST: %v (action %q)", err, pe.ActionId)
	}
	if reqs := p.Requests(); len(reqs) != 1 || reqs[0].Method != "POST" {
		t.Fatalf("a refused call is one POST and no poll, got %d requests", len(reqs))
	}

	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, `{"id":"a7","status":"RUNNING"}`)
			return
		}
		polls++
		w.WriteHeader(429)
		_, _ = io.WriteString(w, `{"message":"slow down"}`)
	}))
	defer srv.Close()
	_, err = actionexecutor.ExecuteRaw(ctx, "x", nil, actionexecutor.BaseUrl(srv.URL), actionexecutor.AuthToken("t"))
	if !errors.As(err, &pe) || pe.StatusCode != 429 || pe.ActionId != "a7" || polls != 1 {
		t.Fatalf("a failed poll: %v (action %q, %d polls)", err, pe.ActionId, polls)
	}
}
