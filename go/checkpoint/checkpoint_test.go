package checkpoint_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Zampfi/zamp-sdk/go/v2/checkpoint"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

// newRun gives the test a home of its own and the context of a run with env.
func newRun(t *testing.T, env map[string]string) (context.Context, string) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	return zampcontext.WithEnv(context.Background(), func(key string) string { return env[key] }), filepath.Join(home, ".agent", "checkpoints")
}

var chain = map[string]string{zampcontext.EnvRerunChainId: "chain-1"}

func open(t *testing.T, ctx context.Context, opts ...checkpoint.Option) *checkpoint.Checkpoint {
	t.Helper()
	cp, err := checkpoint.NewCheckpoint(ctx, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return cp
}

func gives[T any](result T) func(context.Context) (T, error) {
	return func(context.Context) (T, error) { return result, nil }
}

// files is the name and content of every file in dir.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[entry.Name()] = string(data)
	}
	return out
}

func TestAReRunGetsTheTypedResultWithoutRunningTheStep(t *testing.T) {
	type invoice struct {
		ID    string  `json:"id"`
		Lines []int   `json:"lines"`
		Total float64 `json:"total"`
		note  string
	}
	ctx, _ := newRun(t, chain)
	runs := 0
	create := func(context.Context) (invoice, error) {
		runs++
		return invoice{"inv-1", []int{1, 2}, 2.5, "not in the JSON"}, nil
	}
	want := invoice{ID: "inv-1", Lines: []int{1, 2}, Total: 2.5}
	for _, run := range []string{"first run", "re-run"} {
		got, err := checkpoint.Once(ctx, open(t, ctx), "create", create)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v; want %+v", run, got, err, want)
		}
	}
	if runs != 1 {
		t.Errorf("the step ran %d times", runs)
	}
}

// The raw text is the same too: a program may compare or hash it.
func TestARawResultIsTheSameTextOnEveryRun(t *testing.T) {
	ctx, _ := newRun(t, chain)
	for _, run := range []string{"first run", "re-run"} {
		got, err := checkpoint.Once(ctx, open(t, ctx), "raw", gives(json.RawMessage(`{"b":1,"a":"é"}`)))
		if err != nil || string(got) != `{"b": 1, "a": "\u00e9"}` {
			t.Errorf("%s: %s, %v", run, got, err)
		}
	}
}

func TestProgressIsSavedAfterEachStepAndAFailedStepIsNot(t *testing.T) {
	ctx, dir := newRun(t, chain)
	cp := open(t, ctx)
	if _, err := checkpoint.Once(ctx, cp, "one", gives(1)); err != nil {
		t.Fatal(err)
	}
	stopped := errors.New("stopped")
	if _, err := checkpoint.Once(ctx, cp, "two", func(context.Context) (int, error) { return 9, stopped }); err != stopped {
		t.Errorf("the step's own error comes back, got %v", err)
	}
	const name = ".zamp_checkpoint_f49a30d1f2a17bd1.json" // sha256("chain-1")
	if got := files(t, dir); !reflect.DeepEqual(got, map[string]string{name: `{"one": 1}`}) {
		t.Errorf("files %v", got)
	}
	if got, err := checkpoint.Once(ctx, open(t, ctx), "two", gives(2)); got != 2 || err != nil {
		t.Errorf("a re-run runs the failed step: %v, %v", got, err)
	}
}

func TestTheRunKey(t *testing.T) {
	for name, c := range map[string]struct {
		env  map[string]string
		opts []checkpoint.Option
		file string
	}{
		"the rerun chain comes before the tool call": {map[string]string{zampcontext.EnvRerunChainId: "chain-1", zampcontext.EnvToolCallId: "tc-9"}, nil, "f49a30d1f2a17bd1"},
		"the tool call alone":                        {map[string]string{zampcontext.EnvToolCallId: "tc-9"}, nil, "3b1951b18f447760"},
		"a key of its own comes first":               {chain, []checkpoint.Option{checkpoint.Key("manual-key")}, "e813b35ecd205a7c"},
	} {
		ctx, dir := newRun(t, c.env)
		if _, err := checkpoint.Once(ctx, open(t, ctx, c.opts...), "s", gives("x")); err != nil {
			t.Fatal(err)
		}
		if got := files(t, dir); len(got) != 1 || got[".zamp_checkpoint_"+c.file+".json"] == "" {
			t.Errorf("%s: files %v", name, got)
		}
	}
}

func TestWithoutARunKeyProgressIsInMemoryAndSaysSo(t *testing.T) {
	ctx, dir := newRun(t, nil)
	var log bytes.Buffer
	previous := slog.Default()
	defer slog.SetDefault(previous)
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))

	cp := open(t, ctx)
	for i := 0; i < 2; i++ {
		if got, err := checkpoint.Once(ctx, cp, "s", gives([]int{i})); err != nil || got[0] != 0 {
			t.Errorf("call %d: %v, %v", i, got, err)
		}
	}
	if err := cp.Clear(); err != nil {
		t.Fatal(err)
	}
	if got, err := checkpoint.Once(ctx, cp, "s", gives([]int{2})); err != nil || got[0] != 2 {
		t.Errorf("after Clear: %v, %v", got, err)
	}
	if got := files(t, dir); len(got) != 0 {
		t.Errorf("files %v", got)
	}
	if want := "Checkpoint has no run key (ZAMP_RERUN_CHAIN_ID / ZAMP_TOOL_CALL_ID unset, no key=); progress will not be resumed if the script is re-run"; !strings.Contains(log.String(), want) || !strings.Contains(log.String(), " sdk_version=") {
		t.Errorf("log %s", log.String())
	}
}

func TestValueIsFrozen(t *testing.T) {
	ctx, _ := newRun(t, chain)
	now := 100
	for i := 0; i < 2; i++ {
		if got, err := checkpoint.Value(open(t, ctx), "now", func() int { now++; return now }); got != 101 || err != nil {
			t.Errorf("call %d: %d, %v", i, got, err)
		}
	}
}

func TestAResultThatJSONCannotHoldIsAnErrorAndNotSaved(t *testing.T) {
	ctx, dir := newRun(t, chain)
	if _, err := checkpoint.Once(ctx, open(t, ctx), "good", gives(1)); err != nil {
		t.Fatal(err)
	}
	before := files(t, dir)
	for want, step := range map[string]func(context.Context) (any, error){
		"json: unsupported type: func()":          gives[any](func() {}),
		"json: unsupported value: NaN":            gives[any](math.NaN()),
		"it holds a number too large for a float": gives[any](json.RawMessage(`{"a":1e999}`)),
	} {
		_, err := checkpoint.Once(ctx, open(t, ctx), "bad", step)
		if err == nil || err.Error() != "Checkpoint step 'bad' returned a result that is not JSON-serialisable: "+want {
			t.Errorf("got %v, want %s", err, want)
		}
		if got := files(t, dir); !reflect.DeepEqual(got, before) {
			t.Errorf("%s: files %v, want %v", want, got, before)
		}
	}
	if got, err := checkpoint.Once(ctx, open(t, ctx), "good", gives(2)); got != 1 || err != nil {
		t.Errorf("the progress can still be read: %v, %v", got, err)
	}
}

func TestASavedResultOfAnotherTypeIsAnError(t *testing.T) {
	ctx, _ := newRun(t, chain)
	if _, err := checkpoint.Once(ctx, open(t, ctx), "s", gives("text")); err != nil {
		t.Fatal(err)
	}
	if _, err := checkpoint.Once(ctx, open(t, ctx), "s", gives(1)); err == nil || !strings.HasPrefix(err.Error(), "reading the saved result of checkpoint step 's': ") {
		t.Errorf("got %v", err)
	}
}

func TestAFileThatIsNotProgressIsAnErrorBeforeTheStep(t *testing.T) {
	for _, content := range []string{`{"a": 1`, `[1]`, ``, `null`, `5`} {
		ctx, dir := newRun(t, chain)
		cp := open(t, ctx)
		if err := os.WriteFile(filepath.Join(dir, ".zamp_checkpoint_f49a30d1f2a17bd1.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := checkpoint.Once(ctx, cp, "s", func(context.Context) (int, error) { t.Error("the step ran"); return 0, nil })
		if err == nil || !strings.HasPrefix(err.Error(), "reading the saved progress in ") {
			t.Errorf("%q: got %v", content, err)
		}
		for _, got := range files(t, dir) {
			if got != content {
				t.Errorf("%q was replaced by %q", content, got)
			}
		}
	}
}

func TestCallsForOneStepAtTheSameTimeRunItOnce(t *testing.T) {
	ctx, dir := newRun(t, chain)
	cp := open(t, ctx)
	var mu sync.Mutex
	runs := map[string]int{}
	var calls sync.WaitGroup
	for i := 0; i < 40; i++ {
		calls.Add(1)
		go func(step string) {
			defer calls.Done()
			got, err := checkpoint.Once(ctx, cp, step, func(context.Context) (string, error) {
				mu.Lock()
				defer mu.Unlock()
				runs[step]++
				return step, nil
			})
			if got != step || err != nil {
				t.Errorf("%s: %q, %v", step, got, err)
			}
		}(fmt.Sprint("step ", i%8))
	}
	calls.Wait()
	for step, n := range runs {
		if n != 1 {
			t.Errorf("%s ran %d times", step, n)
		}
	}
	var saved map[string]string
	for _, content := range files(t, dir) {
		if err := json.Unmarshal([]byte(content), &saved); err != nil {
			t.Fatal(err)
		}
	}
	if len(runs) != 8 || len(saved) != 8 {
		t.Errorf("ran %v, saved %v", runs, saved)
	}
}

// Each part of a program may open the run's progress for itself: the file is one.
func TestCheckpointsOfOneRunKeepEachOthersSteps(t *testing.T) {
	const steps = 4
	for round := 0; round < 50; round++ {
		ctx, dir := newRun(t, chain)
		var saves sync.WaitGroup
		for i := 0; i < steps; i++ {
			saves.Add(1)
			go func(i int) {
				defer saves.Done()
				cp, err := checkpoint.NewCheckpoint(ctx)
				if err == nil {
					_, err = checkpoint.Once(ctx, cp, fmt.Sprint("step ", i), gives(i))
				}
				if err != nil {
					t.Error(err)
				}
			}(i)
		}
		saves.Wait()
		for _, content := range files(t, dir) {
			var saved map[string]int
			if err := json.Unmarshal([]byte(content), &saved); err != nil || len(saved) != steps {
				t.Fatalf("round %d: %d steps ran and the file is %s (%v)", round, steps, content, err)
			}
		}
	}
}

func TestAWaitForAStepEndsWithItsContext(t *testing.T) {
	ctx, _ := newRun(t, chain)
	cp := open(t, ctx)
	started, finish, first := make(chan struct{}), make(chan struct{}), make(chan error)
	go func() {
		_, err := checkpoint.Once(ctx, cp, "slow", func(context.Context) (int, error) { close(started); <-finish; return 1, nil })
		first <- err
	}()
	<-started
	timer := time.AfterFunc(5*time.Second, func() { close(finish) }) // ends a wait that ignores its context
	hurried, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := checkpoint.Once(hurried, cp, "slow", gives(2)); !errors.Is(err, context.DeadlineExceeded) || err.Error() != "stopped before checkpoint step 'slow': context deadline exceeded" {
		t.Errorf("got %v", err)
	}
	if timer.Stop() {
		close(finish)
	}
	if err := <-first; err != nil {
		t.Errorf("the call that runs the step goes on: %v", err)
	}
	if got, err := checkpoint.Once(ctx, cp, "slow", gives(3)); got != 1 || err != nil {
		t.Errorf("the next call gets its result: %v, %v", got, err)
	}
}

func TestAStepInsideAStep(t *testing.T) {
	ctx, dir := newRun(t, chain)
	cp := open(t, ctx)
	_, err := checkpoint.Once(ctx, cp, "outer", func(ctx context.Context) (string, error) {
		return checkpoint.Once(ctx, cp, "inner", gives("x"))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range files(t, dir) {
		if content != `{"inner": "x", "outer": "x"}` {
			t.Errorf("file %s", content)
		}
	}
}

func TestClearDeletesTheProgress(t *testing.T) {
	ctx, dir := newRun(t, chain)
	cp := open(t, ctx)
	if _, err := checkpoint.Once(ctx, cp, "a", gives(1)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // the second finds nothing to delete
		if err := cp.Clear(); err != nil {
			t.Errorf("Clear %d: %v", i, err)
		}
	}
	if got := files(t, dir); len(got) != 0 {
		t.Errorf("files %v", got)
	}
}

func readOnly(t *testing.T, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

func TestAFolderThatCannotBeWrittenFailsBeforeAnyStep(t *testing.T) {
	ctx, dir := newRun(t, chain)
	readOnly(t, dir)
	_, err := checkpoint.NewCheckpoint(ctx)
	if err == nil || !strings.HasPrefix(err.Error(), "Checkpoint cannot save progress: "+dir+" is not writable (") || !strings.HasSuffix(err.Error(), "). No step has run.") || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("got %v", err)
	}
}

func TestAFailedWriteKeepsTheOldProgress(t *testing.T) {
	ctx, dir := newRun(t, chain)
	cp := open(t, ctx)
	if _, err := checkpoint.Once(ctx, cp, "a", gives(1)); err != nil {
		t.Fatal(err)
	}
	before := files(t, dir)
	readOnly(t, dir)
	if _, err := checkpoint.Once(ctx, cp, "b", gives(2)); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("got %v", err)
	}
	if got := files(t, dir); !reflect.DeepEqual(got, before) {
		t.Errorf("files %v, want %v", got, before)
	}
}

// Two checkpoints of one run can both finish the same step: the second save replaces the first in
// its place, as a Python dict does, and the step is in the file once.
func TestAStepSavedTwiceIsInTheFileOnce(t *testing.T) {
	ctx, dir := newRun(t, chain)
	first, second := open(t, ctx), open(t, ctx)
	if _, err := checkpoint.Once(ctx, first, "a", gives(0)); err != nil {
		t.Fatal(err)
	}
	_, err := checkpoint.Once(ctx, first, "b", func(ctx context.Context) (int, error) {
		// While b runs through one checkpoint, the other finishes it too.
		if _, err := checkpoint.Once(ctx, second, "b", gives(1)); err != nil {
			return 0, err
		}
		return 2, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range files(t, dir) {
		if content != `{"a": 0, "b": 2}` {
			t.Errorf("file %s", content)
		}
	}
}
