// Package zamp is the Go SDK for the Zamp platform. It holds the SDK's version; the work is done by
// the packages under it:
//
//   - actionexecutor: run platform actions
//   - db/datasets: query and change the agent-managed database
//   - logging: lines and tool blocks in the agent's live message
//   - userinput: ask a person and carry on with the answer
//   - checkpoint: skip the steps that ran already when a program is run again
//   - zampcontext: the run environment (channel, branch, eval trial, mock case)
//   - ztest: a stub platform for tests
//
// Version vX.Y.Z of the module is the repository's tag go/vX.Y.Z.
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
