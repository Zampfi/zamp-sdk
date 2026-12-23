package actionexecutor_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/core"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
	"github.com/Zampfi/zamp-sdk/go/v2/ztest"
)

func channelEnv(p *ztest.Pantheon) {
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
	if _, err = actionexecutor.ExecuteRaw(ctx, "nulls", nil); err == nil || err.Error() != "Action act-3 TIMED_OUT: None" {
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

func TestApprovalHaltsWithMarkerAndNoActionLog(t *testing.T) {
	p := ztest.New(t)
	channelEnv(p)
	p.Env[zampcontext.EnvAutoActionLogs] = "true"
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
	if got := strings.Join(p.Calls(), ","); got != "pay" {
		t.Fatalf("calls %s", got)
	}
}

// Python shows each call as a log block when the run turns automatic action logs on; Go sends the
// call alone (PARITY.md), with the summary and the channel in its body as Python sends them.
func TestAutoActionLogsSettingSendsNoLogBlock(t *testing.T) {
	p := ztest.New(t)
	channelEnv(p)
	p.Env[zampcontext.EnvAutoActionLogs] = "true"
	p.Handle("list", func(ztest.Request) ztest.Reply { return ztest.OK(nil) })
	p.Handle("bad", func(ztest.Request) ztest.Reply { return ztest.Failed("nope") })
	ctx := p.Context(context.Background())
	if _, err := actionexecutor.ExecuteRaw(ctx, "list", nil, actionexecutor.Summary("Listing")); err != nil {
		t.Fatal(err)
	}
	if _, err := actionexecutor.ExecuteRaw(ctx, "bad", nil); err == nil {
		t.Fatal("bad passed")
	}
	if got := strings.Join(p.Calls(), ","); got != "list,bad" {
		t.Fatalf("calls %s", got)
	}
	sent, _ := p.Last("list")
	if sent.Body["summary"] != "Listing" || sent.Body["channel_context"] == nil {
		t.Errorf("body %v", sent.Body)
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
		if got := core.ISODuration(d); got != want {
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
