// Package ztest is a stub Zamp platform for tests of code that uses the SDK: an HTTP server that
// answers POST /actions and GET /actions/{id} from per-action handlers and records every
// request, plus CaptureExit for code that halts the process (a call that needs approval, a question
// to a person).
//
//	p := ztest.New(t)
//	p.Handle("agent_db_execute_sql", func(r ztest.Request) ztest.Reply {
//		return ztest.OK(map[string]any{"results": []any{map[string]any{"rows": []any{}}}})
//	})
//	ctx := p.Context(context.Background())
//
// An INLINE request is answered in the POST response. Any other request gets {"id", "status":
// "RUNNING"} and its handler's reply on the first GET /actions/{id}, as the platform's durable
// path does; a handler's HTTP error (HTTPError) is the answer to the POST itself, because the
// platform refuses a request before any action exists.
//
// While a stub is open, the SDK's waits between polls and retries are skipped, so tests using it
// must not run in parallel with other SDK tests.
//
// Log blocks are emit_log calls and questions are request_user_input calls: read them back with
// Requests or Last. A checkpoint's file goes under HOME: give a test its own with
// t.Setenv("HOME", t.TempDir()).
package ztest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/executor"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/proc"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

// Token is the bearer token the stub accepts and its contexts carry.
const Token = "ztest-token"

// Request is one request the stub received.
type Request struct {
	Method string
	Path   string
	Header http.Header
	Body   map[string]any // the decoded JSON body (nil for a GET)
	Action string         // the body's action_name (for a GET: the polled action's)
	Params map[string]any // the body's params
	Raw    []byte
}

// Reply is what a Handler answers with. OK, Failed and HTTPError build the usual ones.
type Reply struct {
	HTTPStatus int
	Body       any
}

// Handler answers one action call. It runs once, when the call arrives.
type Handler func(r Request) Reply

// OK is a completed action with result.
func OK(result any) Reply {
	return Reply{HTTPStatus: 200, Body: map[string]any{"status": executor.ActionStatusCompleted, "result": result, "error": nil}}
}

// Failed is an action that ended FAILED. The platform's client reads a non-null error before the
// status, so the call fails with message as its text.
func Failed(message string) Reply {
	return Reply{HTTPStatus: 200, Body: map[string]any{"status": executor.ActionStatusFailed, "result": nil, "error": message}}
}

// HTTPError is a non-2xx answer with the platform's {"message": ...} body.
func HTTPError(status int, message string) Reply {
	return Reply{HTTPStatus: status, Body: map[string]any{"message": message}}
}

// Platform is a running stub, from New or Start: Handle says what an action answers, Context is what
// the code under test runs with, and Requests, Calls and Last are what it sent.
type Platform struct {
	Server *httptest.Server
	// Env is the run environment the stub's contexts expose (ZAMP_* variables). ZAMP_BASE_URL
	// and ZAMP_AUTH_TOKEN are set to the server and Token.
	Env map[string]string

	mu           sync.Mutex
	restoreSleep func()
	handlers     map[string]Handler
	requests     []Request
	pending      map[string]pendingCall
	nextID       int
}

// pendingCall is an accepted durable call and the answer its first poll gets.
type pendingCall struct {
	request Request
	reply   Reply
}

// New starts a stub, closed when the test ends.
func New(t testing.TB) *Platform {
	p := Start()
	t.Cleanup(p.Close)
	return p
}

// Start starts a stub outside a test (a demo, a local run); Close stops it.
func Start() *Platform {
	p := &Platform{handlers: map[string]Handler{}, pending: map[string]pendingCall{}, Env: map[string]string{}}
	p.Server = httptest.NewServer(http.HandlerFunc(p.serve))
	p.Env[zampcontext.EnvBaseUrl] = p.Server.URL
	p.Env[zampcontext.EnvAuthToken] = Token
	p.restoreSleep = executor.SetSleep(func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
	return p
}

// Close stops the stub and restores the SDK's waits.
func (p *Platform) Close() {
	p.restoreSleep()
	p.Server.Close()
}

// Handle sets the handler of one action.
func (p *Platform) Handle(action string, h Handler) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.handlers[action] = h
}

// Context returns ctx whose SDK calls read p.Env as the run environment.
func (p *Platform) Context(ctx context.Context) context.Context {
	return zampcontext.WithEnv(ctx, func(k string) string { p.mu.Lock(); defer p.mu.Unlock(); return p.Env[k] })
}

// Requests is every request received so far.
func (p *Platform) Requests() []Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Request(nil), p.requests...)
}

// Calls is the action names called (POSTs only), in order.
func (p *Platform) Calls() []string {
	var out []string
	for _, r := range p.Requests() {
		if r.Method == http.MethodPost {
			out = append(out, r.Action)
		}
	}
	return out
}

// Last is the last POST of action (ok false when there is none).
func (p *Platform) Last(action string) (Request, bool) {
	reqs := p.Requests()
	for i := len(reqs) - 1; i >= 0; i-- {
		if reqs[i].Method == http.MethodPost && reqs[i].Action == action {
			return reqs[i], true
		}
	}
	return Request{}, false
}

func (p *Platform) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	req := Request{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Raw: raw}
	if len(raw) > 0 {
		_ = pyjson.Unmarshal(raw, &req.Body)
		req.Action, _ = req.Body["action_name"].(string)
		req.Params, _ = req.Body["params"].(map[string]any)
	}
	if r.Header.Get("Authorization") != "Bearer "+Token {
		p.record(req)
		write(w, HTTPError(401, "invalid token"), "")
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/actions":
		p.mu.Lock()
		p.nextID++
		id := fmt.Sprintf("act-%d", p.nextID)
		h := p.handlers[req.Action]
		p.mu.Unlock()
		p.record(req)
		if h == nil {
			write(w, HTTPError(404, "no action named "+req.Action), "")
			return
		}
		if req.Body["execution_mode"] == string(executor.ExecutionModeInline) {
			write(w, h(req), id)
			return
		}
		reply := h(req)
		if reply.HTTPStatus >= 400 {
			write(w, reply, "") // refused: no action was created, so there is nothing to poll
			return
		}
		p.mu.Lock()
		p.pending[id] = pendingCall{req, reply}
		p.mu.Unlock()
		write(w, Reply{HTTPStatus: 200, Body: map[string]any{"status": executor.ActionStatusRunning}}, id)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/actions/"):
		id := strings.TrimPrefix(r.URL.Path, "/actions/")
		p.mu.Lock()
		call, ok := p.pending[id]
		p.mu.Unlock()
		req.Action = call.request.Action
		p.record(req)
		if !ok {
			write(w, HTTPError(404, "no action "+id), "")
			return
		}
		write(w, call.reply, id)
	default:
		p.record(req)
		write(w, HTTPError(404, "not found"), "")
	}
}

func (p *Platform) record(r Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, r)
}

func write(w http.ResponseWriter, reply Reply, id string) {
	body := reply.Body
	if m, ok := body.(map[string]any); ok && id != "" {
		if _, has := m["status"]; has {
			copied := map[string]any{"id": id}
			for k, v := range m {
				copied[k] = v
			}
			body = copied
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if reply.HTTPStatus != 0 { // a Reply written without one answers 200
		w.WriteHeader(reply.HTTPStatus)
	}
	_ = json.NewEncoder(w).Encode(body)
}

// Exit is what CaptureExit observed: whether the SDK ended the program, with which code, and the
// lines the SDK printed.
type Exit struct {
	Exited bool
	Code   int
	Stdout string
	Stderr string
}

type exitSignal struct{ code int }

// CaptureExit runs fn with the SDK's process exit and its stdout and stderr lines captured: code
// that halts (a call that needs approval, a question to a person) returns here instead of ending the
// test binary. Not safe for parallel tests.
func CaptureExit(fn func()) (e Exit) {
	var out, errOut bytes.Buffer
	restore := proc.Replace(&out, &errOut, func(code int) { panic(exitSignal{code}) })
	defer func() {
		restore()
		e.Stdout, e.Stderr = out.String(), errOut.String()
		if r := recover(); r != nil {
			sig, ok := r.(exitSignal)
			if !ok {
				panic(r)
			}
			e.Exited, e.Code = true, sig.code
		}
	}()
	fn()
	return e
}
