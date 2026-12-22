// Package proc is the process the SDK runs in: where it prints and how it exits. The Python SDK
// prints its marker lines to stdout and calls sys.exit; tests replace these to observe both.
package proc

import (
	"fmt"
	"io"
	"os"
	"sync"
)

var (
	mu     sync.Mutex
	stdout io.Writer = os.Stdout
	exit             = os.Exit
)

// Println writes one line to stdout (Python: print(line, flush=True)).
func Println(line string) {
	mu.Lock()
	w := stdout
	mu.Unlock()
	fmt.Fprintln(w, line)
}

// Exit ends the process with code (Python: sys.exit(code)).
func Exit(code int) {
	mu.Lock()
	f := exit
	mu.Unlock()
	f(code)
}

// Replace swaps stdout and the exit function, returning a func that restores them. Nil keeps the
// current one.
func Replace(out io.Writer, exitFn func(int)) (restore func()) {
	mu.Lock()
	defer mu.Unlock()
	prevOut, prevExit := stdout, exit
	if out != nil {
		stdout = out
	}
	if exitFn != nil {
		exit = exitFn
	}
	return func() {
		mu.Lock()
		defer mu.Unlock()
		stdout, exit = prevOut, prevExit
	}
}
