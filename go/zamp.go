// Package zamp is the Go SDK for the Zamp platform. Each package is the counterpart of one Python
// SDK module and behaves the same on the wire (one conformance suite runs against both):
//
//   - actionexecutor: run platform actions (the Python ActionExecutor)
//   - db/datasets: the agent-managed database
//   - logging: lines and tool blocks in the agent's live message
//   - userinput: ask a person and carry on with the answer
//   - checkpoint: skip the steps that ran already when a program is run again
//   - zampcontext: the run environment (channel, branch, eval trial, mock case)
//   - ztest: a stub platform for tests (Go only)
//
// The Python SDK's other modules (mocks, evals) are Python only until Go code needs one; PARITY.md
// lists them.
//
// Both SDKs share one version number: Go module tags are go/vX.Y.Z, Python releases X.Y.Z.
package zamp

import "runtime/debug"

const modulePath = "github.com/Zampfi/zamp-sdk/go/v2"

// Version is the version of this module in the running program's build ("(devel)" in its own
// repository, "" when the build carries no module information).
func Version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	if info.Main.Path == modulePath {
		return info.Main.Version
	}
	for _, dep := range info.Deps {
		if dep.Path == modulePath {
			if dep.Replace != nil {
				return dep.Replace.Version
			}
			return dep.Version
		}
	}
	return ""
}
