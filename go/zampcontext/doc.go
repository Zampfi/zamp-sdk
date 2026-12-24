// Package zampcontext is the run a program executes in, as the platform injects it: the ZAMP_*
// environment variables, the channel context SDK output attaches to, the branch, eval trial and
// mock case. It is named zampcontext so that it does not clash with Go's own context package.
//
// Every reader takes a context.Context: the environment is os.Getenv unless WithEnv put another
// lookup on the context (a test, or a program that hosts several runs).
package zampcontext
