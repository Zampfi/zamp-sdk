package constants

const (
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
)
