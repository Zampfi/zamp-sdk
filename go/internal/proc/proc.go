// Package proc is the process the SDK runs in: where it prints, how it exits and whose home it
// has. Marker lines go to stdout and the SDK's last words to stderr; tests replace both, and the
// exit, to observe them.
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

// Println writes one line to stdout.
func Println(line string) {
	mu.Lock()
	w := stdout
	mu.Unlock()
	fmt.Fprintln(w, line)
}

// Eprintln writes one line to stderr.
func Eprintln(line string) {
	mu.Lock()
	w := stderr
	mu.Unlock()
	fmt.Fprintln(w, line)
}

// Exit ends the process with code.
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

// HomeDir is the user's home folder: HOME, else the password database (os.UserHomeDir stops at
// HOME). HOME set to nothing counts as not set.
func HomeDir() (string, error) {
	if home := os.Getenv("HOME"); home != "" {
		return home, nil
	}
	u, err := user.Current() // the home in the password database, so every SDK finds the same checkpoint file
	if err != nil {
		return "", fmt.Errorf("finding the home folder: %w", err)
	}
	return u.HomeDir, nil
}
