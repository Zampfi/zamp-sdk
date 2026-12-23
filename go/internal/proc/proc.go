// Package proc is the process the SDK runs in: where it prints, how it exits and whose home it
// has. The Python SDK prints its marker lines to stdout, its last words to stderr, and calls
// sys.exit; tests replace these to observe all three.
package proc

import (
	"fmt"
	"io"
	"os"
	"os/user"
	"sync"
)

var (
	mu     sync.Mutex
	stdout io.Writer = os.Stdout
	stderr io.Writer = os.Stderr
	exit             = os.Exit
)

// Println writes one line to stdout (Python: print(line, flush=True)).
func Println(line string) {
	mu.Lock()
	w := stdout
	mu.Unlock()
	fmt.Fprintln(w, line)
}

// Eprintln writes one line to stderr (Python: print(line, file=sys.stderr)).
func Eprintln(line string) {
	mu.Lock()
	w := stderr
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

// Replace swaps stdout, stderr and the exit function, returning a func that restores them.
func Replace(out, errOut io.Writer, exitFn func(int)) (restore func()) {
	mu.Lock()
	defer mu.Unlock()
	prevOut, prevErr, prevExit := stdout, stderr, exit
	stdout, stderr, exit = out, errOut, exitFn
	return func() {
		mu.Lock()
		defer mu.Unlock()
		stdout, stderr, exit = prevOut, prevErr, prevExit
	}
}

// HomeDir is the user's home folder: HOME, else the password database, as Python's Path.home() finds
// it (os.UserHomeDir stops at HOME). HOME set to nothing counts as not set; Python reads it as "/".
func HomeDir() (string, error) {
	if home := os.Getenv("HOME"); home != "" {
		return home, nil
	}
	u, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("finding the home folder: %w", err)
	}
	return u.HomeDir, nil
}
