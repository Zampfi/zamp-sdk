// Package wire holds the protocol constants that no public package exports: names, keys, markers
// and exit codes that the platform reads. spec/wire.yaml is their source of truth, and spec_test.go
// at the module root checks each one against it. It also mints the ids the SDK sends.
package wire

import (
	"crypto/rand"
	"encoding/hex"
)

const (
	EmitLogAction = "emit_log"
	EmitIDPrefix  = "emit_"

	RequestUserInputAction = "request_user_input"
	// The platform finds this prefix on stdout to tell a program that waits for a person from one
	// that crashed; a JSON object follows it.
	UserInputMarker = "__ZAMP_SDK_USER_INPUT__"
	// UserInputExitCode ends a program that waits for an answer; UserInputFailedExitCode one whose
	// question could not be registered.
	UserInputExitCode                 = 42
	UserInputFailedExitCode           = 1
	PostActionResumeScript            = "resume_script"
	PostActionRunCodeExecutorWorkflow = "run_code_executor_workflow"
	UserInputWorkflowParamsKey        = "_user_input"
	AwaitingUserInputKey              = "_awaiting_user_input"

	CheckpointDir        = ".agent/checkpoints"
	CheckpointFilePrefix = ".zamp_checkpoint_"
)

// NonLoggableActions are the actions never shown as a log block. Sending a log is calling
// emit_log, so showing that call would send another, forever; the eval and mock actions are how a
// run records itself, not its work.
var NonLoggableActions = []string{EmitLogAction, "eval_observed_step", "eval_read_trace", "mock_call"}

// NewID is a fresh random id: Python's uuid.uuid4().hex.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("zamp-sdk: the system gives no random bytes: " + err.Error()) // Python's uuid4 raises too
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b[:])
}

// NewEmitID is a fresh id that pairs a tool_use block with its tool_result.
func NewEmitID() string { return EmitIDPrefix + NewID() }
