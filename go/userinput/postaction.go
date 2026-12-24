package userinput

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/constants"
)

// AwaitingUserInput is what a workflow phase returns after RequestUserInputForPhase: it is halted,
// not finished.
var AwaitingUserInput = map[string]any{constants.AwaitingUserInputKey: true}

// PostAction is what the platform starts once the person answers: ResumeScript or RunWorkflow
// builds one.
type PostAction interface{ postActionType() string }

// resumeScript and runWorkflow have their fields in the order Python writes them.
type resumeScript struct {
	Type    string   `json:"type"`
	Command []string `json:"command"`
	Cwd     *string  `json:"cwd"`
	RunId   *string  `json:"run_id"` // ties the re-run to this run; RequestUserInput sets it
	err     error    // this program's command or folder could not be found; RequestUserInput reports it
}

type runWorkflow struct {
	Type              string         `json:"type"`
	CodeDirectoryPath string         `json:"code_directory_path"`
	WorkflowName      string         `json:"workflow_name"`
	WorkflowParams    map[string]any `json:"workflow_params"`
}

func (a resumeScript) postActionType() string { return a.Type }
func (a runWorkflow) postActionType() string  { return a.Type }

type (
	// ResumeOption is an option of ResumeScript.
	ResumeOption func(*resumeScript)
	// WorkflowOption is an option of RunWorkflow.
	WorkflowOption func(*runWorkflow)
)

// Command is the command to run instead of this program's own; ResumeScript's flags are then not
// used.
func Command(command ...string) ResumeOption {
	return func(s *resumeScript) { s.Command = append([]string{}, command...) }
}

// Cwd is the folder to run the command in instead of the current one.
func Cwd(dir string) ResumeOption { return func(s *resumeScript) { s.Cwd = &dir } }

// WorkflowParams is what the next phase is started with, next to the answer.
func WorkflowParams(params map[string]any) WorkflowOption {
	return func(next *runWorkflow) { maps.Copy(next.WorkflowParams, params) }
}

// ResumeScript runs this program again with the answer: the command it was started with, then flags,
// then the answer as the last argument, in the folder it is in now. Answers to earlier questions
// are already on that command, so they stay on it.
//
// The flags come after the program's own arguments, and package flag stops at the first argument
// that is not a flag. Started as "prog input.csv", the program would be run again as "prog input.csv
// --country ANSWER", would not see the answer, and would ask again, each time. So give every input as
// a flag ("prog --input input.csv"), or parse what follows the other arguments as well.
//
// The command starts with this program's executable, which must still be there: "go run" deletes its
// own when the program ends, so under it give Command("go", "run", ".", ...).
func ResumeScript(flags []string, opts ...ResumeOption) PostAction {
	script := resumeScript{Type: constants.PostActionResumeScript}
	for _, opt := range opts {
		opt(&script)
	}
	if script.Command == nil {
		executable, err := os.Executable()
		script.Command = append(append([]string{executable}, os.Args[1:]...), flags...)
		script.err = err
	}
	if script.Cwd == nil {
		dir, err := os.Getwd()
		script.Cwd = &dir
		script.err = errors.Join(script.err, err)
	}
	return script
}

// RunWorkflow starts the phase workflowName from codeDirectoryPath, the folder this workflow's code
// was run from, as a fresh run. What the phase needs from this one has to be saved, and pointed at
// from the WorkflowParams option.
func RunWorkflow(workflowName, codeDirectoryPath string, opts ...WorkflowOption) PostAction {
	next := runWorkflow{Type: constants.PostActionRunCodeExecutorWorkflow, CodeDirectoryPath: codeDirectoryPath,
		WorkflowName: workflowName, WorkflowParams: map[string]any{}}
	for _, opt := range opts {
		opt(&next)
	}
	return next
}

// wrongPostAction and incompletePostAction refuse a post-action before the question is registered:
// after it, a person would be asked and nothing could act on the answer. The shared cases compare
// the texts word for word.
func wrongPostAction(action PostAction, builder string) error {
	got := "nothing"
	if action != nil {
		got = action.postActionType()
	}
	return fmt.Errorf("request_user_input: post_action must be %s here, got %s. The two runtimes carry on differently — a script is re-run, a workflow's next phase is started — so a post-action is not interchangeable between them.", builder, got)
}

func incompletePostAction(builder string, missing ...string) error {
	return fmt.Errorf("request_user_input: %s does not say what to start — missing %s. Nothing would happen when the user answers.", builder, strings.Join(missing, ", "))
}
