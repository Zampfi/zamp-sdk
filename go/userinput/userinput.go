// Package userinput asks a person one or more questions and carries on with the answer: the Go
// counterpart of the Python SDK's zamp_sdk.user_input.
//
// A program cannot sit idle for a person, so asking ends it: RequestUserInput registers the
// questions, prints a marker line and exits with code 42. Once the person answers, the platform
// runs the program again with the answer at the end of its command line:
//
//	country := flag.String("country", "", "filled in by the platform on the re-run")
//	flag.Parse()
//	if flag.NArg() > 0 { // see ResumeScript
//		return fmt.Errorf("unexpected argument %q: give every input as a flag", flag.Arg(0))
//	}
//	answer, err := userinput.ParseUserInput(*country)
//	if err != nil {
//		return err
//	}
//	if answer == nil { // not answered yet: ask, and end here
//		question, err := userinput.SelectOne("Pick a country", []userinput.InputOption{{Id: "us", Label: "US"}, {Id: "eu", Label: "EU"}})
//		if err != nil {
//			return err
//		}
//		userinput.RequestUserInput(ctx, []userinput.Request{question},
//			userinput.WithPostAction(userinput.ResumeScript([]string{"--country"})))
//	}
//	fmt.Println("chosen:", answer.SelectedOptionFor(0))
//
// The re-run starts from the top, so what the program did before asking has to be saved (package
// checkpoint) or be harmless to do twice. The program ends at the question: its deferred calls do
// not run (Python's finally blocks do).
//
// RequestUserInputForPhase is the form for a phase of a workflow, which ends itself instead of
// exiting.
package userinput

import (
	"context"
	"fmt"
	"strings"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/proc"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/wire"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

// Request is one question. TextInput, SelectOne and MultipleChoice build one; any other value is
// sent as its JSON, for a question the platform takes and this package has no builder for.
type Request any

// InputOption is one option of a SelectOne or MultipleChoice question.
type InputOption struct {
	Id          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// The options are the Python SDK's keyword arguments; an option's type says which functions take it.
type (
	// QuestionOption is an option of TextInput, SelectOne and MultipleChoice.
	QuestionOption func(*question) error
	// RequestOption is an option of RequestUserInput and RequestUserInputForPhase.
	RequestOption func(*PostAction)
)

// FilePath attaches a file that the person can open from the question's card. The path must be
// absolute.
func FilePath(path string) QuestionOption {
	return func(q *question) error {
		if !strings.HasPrefix(path, "/") {
			return fmt.Errorf("file_path must be an absolute path, got %s", pyjson.ReprString(path))
		}
		q.FilePath = path
		return nil
	}
}

// WithPostAction says what starts once the person answers. It is the one option with a "With":
// PostAction is the type.
func WithPostAction(action PostAction) RequestOption {
	return func(chosen *PostAction) { *chosen = action }
}

// question is a Request, its fields in the order Python writes them.
type question struct {
	InputType string `json:"input_type"`
	Question  string `json:"question"`
	Options   any    `json:"options,omitempty"` // []InputOption, sent even when empty; nil for a text question
	FilePath  string `json:"file_path,omitempty"`
}

// TextInput is a free-text question.
func TextInput(text string, opts ...QuestionOption) (Request, error) {
	return ask(question{InputType: "text", Question: text}, opts)
}

// SelectOne is a question with one answer out of choices.
func SelectOne(text string, choices []InputOption, opts ...QuestionOption) (Request, error) {
	return ask(question{InputType: "select_one", Question: text, Options: append([]InputOption{}, choices...)}, opts)
}

// MultipleChoice is a question with any number of answers out of choices.
func MultipleChoice(text string, choices []InputOption, opts ...QuestionOption) (Request, error) {
	return ask(question{InputType: "multiple_choice", Question: text, Options: append([]InputOption{}, choices...)}, opts)
}

func ask(q question, opts []QuestionOption) (Request, error) {
	for _, opt := range opts {
		if err := opt(&q); err != nil {
			return nil, err
		}
	}
	return q, nil
}

func postActionOf(opts []RequestOption) PostAction {
	var action PostAction
	for _, opt := range opts {
		opt(&action)
	}
	return action
}

// RequestUserInput asks the questions and ends the program: it does not return. Its post-action is
// a ResumeScript; without one, the platform runs the program again as it was started, with the
// answer after its last argument. A RunWorkflow is refused, as Python refuses it in a script.
//
// If the questions cannot be registered, the reason goes to stderr and the exit code is 1: an error
// returned here could be passed over, and the program would go on without the answer.
func RequestUserInput(ctx context.Context, requests []Request, opts ...RequestOption) {
	var runID *string
	if id := zampcontext.Env(ctx)(zampcontext.EnvRunId); id != "" {
		runID = &id
	}
	if err := registerForScript(ctx, requests, postActionOf(opts), runID); err != nil {
		proc.Eprintln("request_user_input failed: " + err.Error())
		proc.Exit(wire.UserInputFailedExitCode)
		return // only when a test replaced the exit
	}
	marker, _ := pyjson.Dumps(struct {
		Hitl         bool    `json:"hitl"`
		RunId        *string `json:"run_id"`
		RequestId    string  `json:"request_id"`
		NumQuestions int     `json:"num_questions"`
	}{true, runID, wire.NewID(), len(requests)})
	proc.Println(wire.UserInputMarker + " " + marker)
	proc.Exit(wire.UserInputExitCode)
}

func registerForScript(ctx context.Context, requests []Request, action PostAction, runID *string) error {
	const builder = "resume_script(...)"
	if action == nil {
		action = ResumeScript(nil)
	}
	script, ok := action.(resumeScript)
	switch {
	case !ok:
		return wrongPostAction(action, builder)
	case script.err != nil:
		return script.err
	case len(script.Command) == 0:
		return incompletePostAction(builder, "command")
	}
	script.RunId = runID
	return register(ctx, requests, script, "Request human input from a sandboxed script")
}

// RequestUserInputForPhase asks the questions for a phase of a workflow and returns; the phase then
// ends itself by returning AwaitingUserInput. Its post-action has to be a RunWorkflow: the phase to
// start with the answer, which reads it with UserInputFrom. An error means that nothing was
// registered: fail the phase, or nothing would ever start the next one.
//
// It is Python's request_user_input on an ActionsHub host. Python tells the two forms apart by the
// host; Go runs on the API host only, so the second form has a name of its own. Its caller is Go code
// that runs a workflow's phases; the platform has no host for Go phases yet.
func RequestUserInputForPhase(ctx context.Context, requests []Request, opts ...RequestOption) error {
	const builder = "run_workflow(...)"
	action := postActionOf(opts)
	next, ok := action.(runWorkflow)
	if !ok {
		return wrongPostAction(action, builder)
	}
	var missing []string
	if next.CodeDirectoryPath == "" {
		missing = append(missing, "code_directory_path")
	}
	if next.WorkflowName == "" {
		missing = append(missing, "workflow_name")
	}
	if len(missing) > 0 {
		return incompletePostAction(builder, missing...)
	}
	return register(ctx, requests, next, "Ask the user and halt until the next phase is started")
}

func register(ctx context.Context, requests []Request, action PostAction, summary string) error {
	params := struct {
		Requests   []Request  `json:"requests"`
		PostAction PostAction `json:"post_action"`
	}{append([]Request{}, requests...), action}
	return actionexecutor.Execute(ctx, wire.RequestUserInputAction, params, nil, actionexecutor.Summary(summary))
}
