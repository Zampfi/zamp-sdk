package executor_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/constants"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/executor"
)

type reply struct {
	status int
	body   string
}

const (
	running = `{"id":"a1","status":"RUNNING"}`
	done    = `{"id":"a1","status":"COMPLETED","result":{"ok":true},"error":null}`
)

// platform answers with replies in order (the last one repeats) and records "METHOD path".
func platform(t *testing.T, replies ...reply) (executor.SdkConfig, func() []string) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		rp := replies[min(len(seen), len(replies)-1)]
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.WriteHeader(rp.status)
		_, _ = io.WriteString(w, rp.body)
	}))
	t.Cleanup(srv.Close)
	return executor.SdkConfig{BaseUrl: srv.URL, AuthToken: "t"}, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// waits records the SDK's waits between requests instead of sleeping them.
func waits(t *testing.T) *[]time.Duration {
	var slept []time.Duration
	t.Cleanup(executor.SetSleep(func(ctx context.Context, d time.Duration) error {
		slept = append(slept, d)
		return ctx.Err()
	}))
	return &slept
}

func repeat(r reply, n int) []reply {
	out := make([]reply, n)
	for i := range out {
		out[i] = r
	}
	return out
}

func seconds(ds []time.Duration) []float64 {
	out := make([]float64, len(ds))
	for i, d := range ds {
		out[i] = d.Seconds()
	}
	return out
}

func TestPollBacksOffTo30Seconds(t *testing.T) {
	// POST, then 17 polls: a 503 in the middle backs off like a RUNNING answer and is not fatal.
	replies := append([]reply{{200, running}, {200, running}, {200, running}, {503, `{"message":"busy"}`}}, repeat(reply{200, running}, 13)...)
	cfg, seen := platform(t, append(replies, reply{200, done})...)
	slept := waits(t)
	got, err := executor.Execute(context.Background(), executor.Request{Action: "x", Config: cfg})
	if err != nil || string(got) != `{"ok":true}` {
		t.Fatalf("%s %v", got, err)
	}
	// x1.5 from 0.1 s, as Python counts it; a Duration drops what is below a nanosecond.
	want := []float64{0.1, 0.15, 0.225, 0.3375, 0.50625, 0.759375, 1.1390625, 1.70859375, 2.562890625, 3.8443359375,
		5.76650390625, 8.649755859375, 12.9746337890625, 19.46195068359375, 29.192926025390625, 30, 30}
	got1 := seconds(*slept)
	for i := range want {
		if len(got1) != len(want) || got1[i] < want[i]-1e-6 || got1[i] > want[i] {
			t.Fatalf("poll waits\n got %v\nwant %v", got1, want)
		}
	}
	if n := len(seen()); n != 18 || seen()[1] != "GET /actions/a1" {
		t.Fatalf("requests %v", seen())
	}
}

func TestPostRetriesA5xxWithBackoffAndNothingElse(t *testing.T) {
	cfg, seen := platform(t, append(repeat(reply{503, `{"message":"busy"}`}, 7), reply{200, running}, reply{200, done})...)
	slept := waits(t)
	if _, err := executor.Execute(context.Background(), executor.Request{Action: "x", Config: cfg}); err != nil {
		t.Fatal(err)
	}
	if want := []float64{1, 2, 4, 8, 16, 30, 30, 0.1}; !reflect.DeepEqual(seconds(*slept), want) {
		t.Fatalf("POST retry waits, then the first poll\n got %v\nwant %v", seconds(*slept), want)
	}
	if n := len(seen()); n != 9 {
		t.Fatalf("requests %v", seen())
	}

	// A 4xx is final, and an INLINE call is never sent twice: a failed one may already have run.
	for name, req := range map[string]executor.Request{"a 4xx": {Action: "x"}, "INLINE": {Action: "x", Mode: executor.ExecutionModeInline}} {
		status := 503
		if name == "a 4xx" {
			status = 422
		}
		cfg, seen := platform(t, reply{status, `{"message":"no"}`})
		req.Config = cfg
		var pe *executor.HttpClientError
		if _, err := executor.Execute(context.Background(), req); !errors.As(err, &pe) || pe.StatusCode != status || len(seen()) != 1 {
			t.Fatalf("%s: %v after %v", name, err, seen())
		}
	}
}

func TestTheTimeOneRequestMayTake(t *testing.T) {
	var asked []time.Duration
	t.Cleanup(executor.SetRequestTimeout(func(d time.Duration) time.Duration { asked = append(asked, d); return d }))
	waits(t)
	for _, c := range []struct {
		req  executor.Request
		want []time.Duration
	}{
		{executor.Request{}, []time.Duration{30 * time.Second, 30 * time.Second}}, // DURABLE: the POST, then one poll
		{executor.Request{Mode: executor.ExecutionModeInline}, []time.Duration{70 * time.Second}},
		{executor.Request{Mode: executor.ExecutionModeInline, StartToClose: 90 * time.Second}, []time.Duration{100 * time.Second}},
		{executor.Request{Mode: executor.ExecutionModeInline, StartToClose: 1500 * time.Millisecond}, []time.Duration{12 * time.Second}},
	} {
		asked = nil
		c.req.Action = "x"
		c.req.Config, _ = platform(t, reply{200, done})
		if _, err := executor.Execute(context.Background(), c.req); err != nil || !reflect.DeepEqual(asked, c.want) {
			t.Fatalf("%+v: asked %v, want %v (%v)", c.req, asked, c.want, err)
		}
	}
}

func TestThePollWindowIsAnHourOrTheStartToCloseTimeout(t *testing.T) {
	for _, c := range []struct {
		startToClose time.Duration
		window       time.Duration
		text         string
	}{
		{0, time.Hour, "Action a1 did not complete within 3600.0s"},
		{10 * time.Minute, time.Hour, "Action a1 did not complete within 3600.0s"},
		{2 * time.Hour, 2 * time.Hour, "Action a1 did not complete within 7200.0s"},
	} {
		cfg, _ := platform(t, reply{200, running})
		slept := waits(t)
		_, err := executor.Execute(context.Background(), executor.Request{Action: "x", Config: cfg, StartToClose: c.startToClose})
		var pe *executor.HttpClientError
		if !errors.As(err, &pe) || pe.Kind != executor.KindTimeoutError || pe.ActionId != "a1" || err.Error() != c.text {
			t.Fatalf("start-to-close %v: %#v", c.startToClose, err)
		}
		var total time.Duration
		for _, d := range *slept {
			total += d
		}
		if total < c.window || total >= c.window+constants.PollMaxInterval {
			t.Fatalf("start-to-close %v: polled for %v, want %v", c.startToClose, total, c.window)
		}
	}
}

// A caller that stops waiting must learn which action it left running.
func TestStoppingWhileWaitingNamesTheAction(t *testing.T) {
	cfg, _ := platform(t, reply{200, running})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(executor.SetSleep(func(ctx context.Context, _ time.Duration) error { cancel(); return ctx.Err() }))
	_, err := executor.Execute(ctx, executor.Request{Action: "x", Config: cfg})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "action a1") {
		t.Fatalf("got %v", err)
	}

	cfg, _ = platform(t, reply{503, `{"message":"busy"}`})
	ctx, cancel = context.WithCancel(context.Background())
	t.Cleanup(executor.SetSleep(func(ctx context.Context, _ time.Duration) error { cancel(); return ctx.Err() }))
	_, err = executor.Execute(ctx, executor.Request{Action: "x", Config: cfg})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("got %v", err)
	}
}

// The token goes to the origin it was sent to and to no other: a redirect to another host, port
// or scheme is followed without it, as the Python SDK's HTTP client does.
func TestARedirectToAnotherOriginGetsNoToken(t *testing.T) {
	var seenAuth []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = append(seenAuth, "other:"+r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, done)
	}))
	t.Cleanup(other.Close)
	var first *httptest.Server
	first = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = append(seenAuth, "first:"+r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/actions":
			http.Redirect(w, r, other.URL+"/elsewhere", http.StatusTemporaryRedirect) // another port
		case "/same/actions":
			http.Redirect(w, r, first.URL+"/same/moved", http.StatusTemporaryRedirect)
		default:
			_, _ = io.WriteString(w, done)
		}
	}))
	t.Cleanup(first.Close)
	inline := executor.Request{Action: "x", Mode: executor.ExecutionModeInline, Config: executor.SdkConfig{BaseUrl: first.URL, AuthToken: "secret"}}
	if _, err := executor.Execute(context.Background(), inline); err != nil {
		t.Fatal(err)
	}
	if want := []string{"first:Bearer secret", "other:"}; !reflect.DeepEqual(seenAuth, want) {
		t.Fatalf("another origin: got %q, want %q", seenAuth, want)
	}
	seenAuth = nil
	inline.Config.BaseUrl = first.URL + "/same"
	if _, err := executor.Execute(context.Background(), inline); err != nil {
		t.Fatal(err)
	}
	if want := []string{"first:Bearer secret", "first:Bearer secret"}; !reflect.DeepEqual(seenAuth, want) {
		t.Fatalf("the same origin: got %q, want %q", seenAuth, want)
	}
}

// An answer cut off before its end is a network error, whatever its status line said: it is not
// retried, as in Python (whose client never sees the status of an answer it could not read).
func TestA5xxCutMidBodyIsNotRetried(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = buf.WriteString("HTTP/1.1 503 Service Unavailable\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"message\":")
		_ = buf.Flush()
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	waits(t)
	_, err := executor.Execute(context.Background(), executor.Request{Action: "x", Config: executor.SdkConfig{BaseUrl: srv.URL, AuthToken: "t"}})
	var pe *executor.HttpClientError
	if !errors.As(err, &pe) || pe.StatusCode != 0 || !strings.HasPrefix(err.Error(), "Network error: ") || requests != 1 {
		t.Fatalf("got %v (status %d) after %d requests", err, pe.StatusCode, requests)
	}
}

// An id that makes no address is an answer the SDK cannot use. It must not read as invalid input,
// which says that nothing was sent: the action exists.
func TestAnIdThatCannotBePolledIsAnInvalidResponse(t *testing.T) {
	cfg, seen := platform(t, reply{200, `{"id":"%zz","status":"RUNNING"}`})
	waits(t)
	_, err := executor.Execute(context.Background(), executor.Request{Action: "x", Config: cfg})
	if !errors.Is(err, executor.ErrInvalidResponse) || errors.Is(err, executor.ErrValidation) || len(seen()) != 1 {
		t.Fatalf("got %v after %v", err, seen())
	}
}

// The timeout goes out as Python's total_seconds() writes it, and every request with a body says
// that the body is JSON.
// The action exists and its id is known: an answer of a poll that cannot be used still names it.
func TestAPollAnswerWithoutAStatusNamesTheAction(t *testing.T) {
	cfg, _ := platform(t, reply{200, running}, reply{200, `{"id":"a1"}`})
	waits(t)
	_, err := executor.Execute(context.Background(), executor.Request{Action: "a", Config: cfg})
	var pe *executor.HttpClientError
	if !errors.As(err, &pe) || pe.ActionId != "a1" || !errors.Is(err, executor.ErrInvalidResponse) {
		t.Fatalf("%#v", err)
	}
}

func TestTheTimeoutAndTheContentTypeAsPythonSendsThem(t *testing.T) {
	var bodies, types []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies, types = append(bodies, string(b)), append(types, r.Method+" "+r.Header.Get("Content-Type"))
		_, _ = io.WriteString(w, done)
	}))
	t.Cleanup(srv.Close)
	waits(t)
	cfg := executor.SdkConfig{BaseUrl: srv.URL, AuthToken: "t"}
	for _, d := range []time.Duration{1118 * time.Millisecond, 90 * time.Second, 2500 * time.Microsecond} {
		if _, err := executor.Execute(context.Background(), executor.Request{Action: "x", Config: cfg, StartToClose: d, Mode: executor.ExecutionModeInline}); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []string{`"start_to_close_timeout_seconds": 1.118,`, `"start_to_close_timeout_seconds": 90.0,`, `"start_to_close_timeout_seconds": 0.0025,`} {
		if !strings.Contains(bodies[i], want) {
			t.Errorf("body %s\nwant %s", bodies[i], want)
		}
	}
	bodies, types = nil, nil
	if _, err := executor.Execute(context.Background(), executor.Request{Action: "x", Config: executor.SdkConfig{BaseUrl: srv.URL, AuthToken: "t"}}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"POST application/json", "GET "}; !reflect.DeepEqual(types, want) {
		t.Errorf("content types %q, want %q", types, want)
	}
}

// An answer whose body does not arrive in time is a request that timed out, as in Python, not a
// network error.
func TestABodyThatComesTooLateIsATimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-release
	}))
	t.Cleanup(srv.Close)
	defer close(release)
	t.Cleanup(executor.SetRequestTimeout(func(time.Duration) time.Duration { return 50 * time.Millisecond }))
	_, err := executor.Execute(context.Background(), executor.Request{Action: "x", Mode: executor.ExecutionModeInline, Config: executor.SdkConfig{BaseUrl: srv.URL, AuthToken: "t"}})
	if err == nil || err.Error() != "Request timed out: " {
		t.Fatalf("got %v", err)
	}
}

// When the caller stops a call (cancel or its own deadline), it gets the context's error and never
// an HttpClientError, at whatever moment the stop comes: in the POST, between polls, or in a poll.
// The SDK's own wait for an answer is the HttpClientError "Request timed out: ".
func TestTheCallersStopIsAlwaysTheContextsError(t *testing.T) {
	var cancel context.CancelFunc
	stopOn := ""
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == stopOn {
			cancel()
			<-release // the answer never comes
			return
		}
		_, _ = io.WriteString(w, running)
	}))
	t.Cleanup(srv.Close)
	defer close(release)
	waits(t)
	cfg := executor.SdkConfig{BaseUrl: srv.URL, AuthToken: "t"}
	for _, c := range []struct {
		method, mode, text string
	}{
		{"POST", "INLINE", "stopped during POST /actions"},
		{"POST", "", "stopped during POST /actions"},
		{"GET", "", "stopped while waiting for action a1"},
	} {
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		stopOn = c.method
		_, err := executor.Execute(ctx, executor.Request{Action: "x", Config: cfg, Mode: executor.ExecutionMode(c.mode)})
		var pe *executor.HttpClientError
		if errors.As(err, &pe) || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s %s: got %#v (%v), want the context's error with %q", c.method, c.mode, err, err, c.text)
		}
	}

	stopOn = "POST"
	cancel = func() {}
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer stop()
	_, err := executor.Execute(ctx, executor.Request{Action: "x", Config: cfg, Mode: executor.ExecutionModeInline})
	var pe *executor.HttpClientError
	if errors.As(err, &pe) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the caller's deadline: got %#v", err)
	}
}

// A kept connection is used again only within a second, so a request never goes out on one that
// the server has just closed for being idle: such a POST fails with no way to tell whether it ran.
func TestAKeptConnectionIsUsedAgainOnlyWithinASecond(t *testing.T) {
	var opened atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, done) }))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	call := func() {
		t.Helper()
		if _, err := executor.Execute(context.Background(), executor.Request{Action: "x", Mode: executor.ExecutionModeInline, Config: executor.SdkConfig{BaseUrl: srv.URL, AuthToken: "t"}}); err != nil {
			t.Fatal(err)
		}
	}
	call()
	call()
	if n := opened.Load(); n != 1 {
		t.Fatalf("two calls in a row opened %d connections, want 1", n)
	}
	time.Sleep(1200 * time.Millisecond)
	call()
	if n := opened.Load(); n != 2 {
		t.Fatalf("a call after more than a second opened %d connections in all, want 2", n)
	}
}
