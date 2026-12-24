// Package checkpoint makes a program resumable: when it is run again from the top, a step that
// already ran is skipped and its saved result comes back. It is the Go counterpart of the Python
// SDK's zamp_sdk.checkpoint, and writes the same file.
//
//	cp, err := checkpoint.NewCheckpoint(ctx)
//	if err != nil {
//		return err
//	}
//	invoice, err := checkpoint.Once(ctx, cp, "create invoice", func(ctx context.Context) (Invoice, error) {
//		var out Invoice
//		err := actionexecutor.Execute(ctx, "create_invoice", params, &out)
//		return out, err
//	})
//
// Progress is a JSON object, step to result, in a file under ~/.agent/checkpoints/, rewritten
// atomically after every step. Each run has a file of its own: its name comes from
// ZAMP_RERUN_CHAIN_ID, which all re-runs of one program share, else from ZAMP_TOOL_CALL_ID. The Key
// option names the run outside the platform. With none of the three, progress is kept in memory
// only, and a warning in the log says so.
//
// The file belongs to the run, not to the program: two programs of one run that name a step alike
// read each other's result, and Clear deletes the progress of both. Give steps names of their own.
//
// A result is its JSON: what JSON does not carry (an unexported field) is lost, on the first run
// too, so that the first run and a re-run see the same value. A result that JSON has no form for (a
// func, NaN, a number too large for a float) is an error and is not saved. Python saves the last two
// as NaN and Infinity, which Go could not read back.
//
// All the checkpoints of one process that share a run share its file safely. Two processes that save
// steps of one run at the same moment can lose one, as in Python.
//
// Once and Value are functions, not methods as in Python, because a Go method cannot have a type
// parameter.
package checkpoint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/logger"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/proc"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/wire"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

// Checkpoint is the saved progress of one run. It may be used from several goroutines.
type Checkpoint struct {
	running sync.Map // step name to a chan struct{} with one slot, which is taken while the step runs

	path   string      // "" keeps the progress in memory
	mu     *sync.Mutex // guards memory, or a read of the file with the write that follows it
	memory progress
}

// fileLocks is path to *sync.Mutex: the checkpoints of one run share its file, so they share a lock.
var fileLocks sync.Map

// Option changes NewCheckpoint.
type Option func(*options)

type options struct{ key string }

// Key names the run, in place of the ids the platform gives it (NewCheckpoint).
func Key(key string) Option { return func(o *options) { o.key = key } }

// NewCheckpoint opens the progress of this run. It fails when progress could not be saved: better
// now than after the first step has run.
func NewCheckpoint(ctx context.Context, opts ...Option) (*Checkpoint, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	key := runKey(o.key, zampcontext.Env(ctx))
	if key == "" {
		logger.Default().WarnContext(ctx, fmt.Sprintf("Checkpoint has no run key (%s / %s unset, no key=); progress will not be resumed if the script is re-run",
			zampcontext.EnvRerunChainId, zampcontext.EnvToolCallId))
		return &Checkpoint{mu: &sync.Mutex{}}, nil
	}
	home, err := proc.HomeDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home, wire.CheckpointDir)
	if err := ensureWritable(dir); err != nil {
		return nil, fmt.Errorf("Checkpoint cannot save progress: %s is not writable (%w). No step has run.", dir, err)
	}
	digest := sha256.Sum256([]byte(key))
	path := filepath.Join(dir, wire.CheckpointFilePrefix+hex.EncodeToString(digest[:8])+".json")
	lock, _ := fileLocks.LoadOrStore(path, &sync.Mutex{})
	return &Checkpoint{path: path, mu: lock.(*sync.Mutex)}, nil
}

func runKey(key string, getenv zampcontext.Getenv) string {
	for _, candidate := range []string{key, getenv(zampcontext.EnvRerunChainId), getenv(zampcontext.EnvToolCallId)} {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}

func ensureWritable(dir string) error {
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	probe, err := os.CreateTemp(dir, wire.CheckpointFilePrefix+"*.probe")
	if err != nil {
		return err
	}
	return errors.Join(probe.Close(), os.Remove(probe.Name()))
}

// Once runs fn unless step is saved already, and returns the saved result. When fn fails, its error
// comes back and nothing is saved. Of several calls for one step of cp at the same time, one runs fn
// and the others wait for its result, or for their ctx to end.
func Once[T any](ctx context.Context, cp *Checkpoint, step string, fn func(context.Context) (T, error)) (T, error) {
	var out T
	saved, err := cp.once(ctx, step, func() (any, error) { return fn(ctx) })
	if err != nil {
		return out, err
	}
	if err := pyjson.Unmarshal(saved, &out); err != nil {
		return out, fmt.Errorf("reading the saved result of checkpoint step %s: %w", pyjson.ReprString(step), err)
	}
	return out, nil
}

// Value freezes what fn gives, a timestamp for example, the first time it is asked for, so that
// every re-run gets the same value.
func Value[T any](cp *Checkpoint, step string, fn func() T) (T, error) {
	return Once(context.Background(), cp, step, func(context.Context) (T, error) { return fn(), nil })
}

// Clear deletes the saved progress.
func (cp *Checkpoint) Clear() error {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.memory = progress{}
	if cp.path == "" {
		return nil
	}
	if err := os.Remove(cp.path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// once is the saved result of step, after running fn for it when it has none.
func (cp *Checkpoint) once(ctx context.Context, step string, fn func() (any, error)) (json.RawMessage, error) {
	leave, err := cp.enter(ctx, step)
	if err != nil {
		return nil, fmt.Errorf("stopped before checkpoint step %s: %w", pyjson.ReprString(step), err)
	}
	defer leave()

	cp.mu.Lock()
	soFar, err := cp.load()
	saved, done := soFar.results[step]
	cp.mu.Unlock()
	if err != nil || done {
		return saved, err
	}
	result, err := fn()
	if err != nil {
		return nil, err
	}
	text, err := dumps(result)
	if err != nil {
		return nil, fmt.Errorf("Checkpoint step %s returned a result that is not JSON-serialisable: %w", pyjson.ReprString(step), err)
	}
	return text, cp.record(step, text)
}

// enter takes the step's slot, waiting while another call has it. leave gives it back.
func (cp *Checkpoint) enter(ctx context.Context, step string) (leave func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	slot, _ := cp.running.LoadOrStore(step, make(chan struct{}, 1))
	running := slot.(chan struct{})
	select {
	case running <- struct{}{}:
		return func() { <-running }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// dumps is result as its text in the file, which has to be JSON that can be read again.
func dumps(result any) (json.RawMessage, error) {
	text, err := pyjson.Dumps(result)
	if err == nil && !json.Valid([]byte(text)) {
		err = errors.New("it holds a number too large for a float") // written as Infinity, as Python does
	}
	return json.RawMessage(text), err
}

// record saves the result of step. It reads the progress again: other steps may have finished while
// this one ran.
func (cp *Checkpoint) record(step string, result json.RawMessage) error {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	saved, err := cp.load()
	if err != nil {
		return err
	}
	if saved.results == nil {
		saved.results = map[string]json.RawMessage{}
	}
	if _, ok := saved.results[step]; !ok {
		saved.steps = append(saved.steps, step)
	}
	saved.results[step] = result
	if cp.path == "" {
		cp.memory = saved
		return nil
	}
	return replaceFile(cp.path, saved.text())
}

func (cp *Checkpoint) load() (progress, error) {
	if cp.path == "" {
		return cp.memory, nil
	}
	data, err := os.ReadFile(cp.path)
	if errors.Is(err, fs.ErrNotExist) {
		return progress{}, nil
	}
	if err != nil {
		return progress{}, err
	}
	saved := progress{steps: pyjson.Keys(data)}
	err = json.Unmarshal(data, &saved.results)
	if err == nil && saved.results == nil {
		err = errors.New("it is null, not an object")
	}
	if err != nil {
		return progress{}, fmt.Errorf("reading the saved progress in %s: %w", cp.path, err)
	}
	return saved, nil
}

// progress is the results so far, and the steps in the order they finished: the order that
// Python's dict, and so its file, keeps.
type progress struct {
	steps   []string
	results map[string]json.RawMessage
}

// text is the progress as Python's json.dump writes it.
func (p progress) text() string {
	members := make([]string, len(p.steps))
	for i, step := range p.steps {
		members[i] = pyjson.Quote(step) + ": " + string(p.results[step])
	}
	return "{" + strings.Join(members, ", ") + "}"
}

// replaceFile writes text to path in one move: a program stopped half way leaves the old file.
func replaceFile(path, text string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), wire.CheckpointFilePrefix+"*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.WriteString(text)
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return nil
}
