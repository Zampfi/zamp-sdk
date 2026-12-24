package constants

const (
	EmitLogAction = "emit_log"
	EmitIDPrefix  = "emit_"
)

// NonLoggableActions are the actions never shown as a log block. Sending a log is calling
// emit_log, so showing that call would send another, forever; the eval and mock actions are how a
// run records itself, not its work.
var NonLoggableActions = []string{EmitLogAction, "eval_observed_step", "eval_read_trace", "mock_call"}
