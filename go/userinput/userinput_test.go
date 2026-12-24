package userinput_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/user"
	"reflect"
	"strings"
	"testing"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/proc"
	"github.com/Zampfi/zamp-sdk/go/v2/userinput"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
	"github.com/Zampfi/zamp-sdk/go/v2/ztest"
)

// platform is a stub that registers every question, and the context of a run on it.
func platform(t *testing.T) (*ztest.Platform, context.Context) {
	p := ztest.New(t)
	p.Handle("request_user_input", func(ztest.Request) ztest.Reply { return ztest.OK(nil) })
	return p, p.Context(context.Background())
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	text, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestQuestionsAreWrittenAsPythonWritesThem(t *testing.T) {
	options := []userinput.InputOption{{Id: "us", Label: "US"}, {Id: "eu", Label: "EU", Description: "Europe"}}
	const optionsJSON = `[{"id":"us","label":"US"},{"id":"eu","label":"EU","description":"Europe"}]`
	file := userinput.FilePath("/home/u/a.pdf")
	for _, c := range []struct {
		build func() (userinput.Request, error)
		want  string
	}{
		{func() (userinput.Request, error) { return userinput.TextInput("Why?") }, `{"input_type":"text","question":"Why?"}`},
		{func() (userinput.Request, error) { return userinput.TextInput("Why?", file) }, `{"input_type":"text","question":"Why?","file_path":"/home/u/a.pdf"}`},
		{func() (userinput.Request, error) { return userinput.SelectOne("Pick", options, file) }, `{"input_type":"select_one","question":"Pick","options":` + optionsJSON + `,"file_path":"/home/u/a.pdf"}`},
		{func() (userinput.Request, error) { return userinput.MultipleChoice("Pick", options) }, `{"input_type":"multiple_choice","question":"Pick","options":` + optionsJSON + `}`},
		{func() (userinput.Request, error) { return userinput.SelectOne("Pick", nil) }, `{"input_type":"select_one","question":"Pick","options":[]}`},
	} {
		q, err := c.build()
		if got := asJSON(t, q); err != nil || got != c.want {
			t.Errorf("got %s (%v), want %s", got, err, c.want)
		}
	}
	for _, bad := range []string{"", "plan.md", "~/plan.md"} {
		if q, err := userinput.TextInput("Why?", userinput.FilePath(bad)); q != nil || err == nil || err.Error() != "file_path must be an absolute path, got '"+bad+"'" {
			t.Errorf("%q: %v, %v", bad, q, err)
		}
	}
}

func TestAnAnswerThatIsNotJSONIsLoggedAndReadsAsNone(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	defer slog.SetDefault(previous)
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	if answer, err := userinput.ParseUserInput("{"); answer != nil || err != nil {
		t.Errorf("got %v, %v", answer, err)
	}
	if line := log.String(); !strings.Contains(line, "parse_user_input: value is not valid JSON") || !strings.Contains(line, " sdk_version=") {
		t.Errorf("log %s", line)
	}
}

func TestResumeScriptRunsThisProgramAgain(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	args := os.Args
	defer func() { os.Args = args }()
	os.Args = []string{"tool", "--country", `{"responses": []}`} // a re-run: it has an earlier answer

	for name, c := range map[string]struct {
		action  userinput.PostAction
		command []string
		cwd     string
	}{
		"as it was started": {userinput.ResumeScript(nil), []string{executable, "--country", `{"responses": []}`}, here},
		"with a flag":       {userinput.ResumeScript([]string{"--tier"}), []string{executable, "--country", `{"responses": []}`, "--tier"}, here},
		"another command":   {userinput.ResumeScript([]string{"--unused"}, userinput.Command("go", "run", "."), userinput.Cwd("/w")), []string{"go", "run", "."}, "/w"},
	} {
		want := asJSON(t, map[string]any{"type": "resume_script", "command": c.command, "cwd": c.cwd, "run_id": nil})
		var got, wanted any
		if json.Unmarshal([]byte(asJSON(t, c.action)), &got) != nil || json.Unmarshal([]byte(want), &wanted) != nil || !reflect.DeepEqual(got, wanted) {
			t.Errorf("%s: %s, want %s", name, asJSON(t, c.action), want)
		}
	}
}

func TestAskingWithoutAPostActionResumesThisProgram(t *testing.T) {
	p, ctx := platform(t)
	p.Env[zampcontext.EnvRunId] = "run-1"
	exit := ztest.CaptureExit(func() {
		userinput.RequestUserInput(ctx, []userinput.Request{map[string]any{"input_type": "file", "question": "Attach it"}})
	})
	if !exit.Exited || exit.Code != 42 || exit.Stderr != "" || !strings.HasPrefix(exit.Stdout, `__ZAMP_SDK_USER_INPUT__ {"hitl": true, "run_id": "run-1", "request_id": "`) {
		t.Fatalf("exit %+v", exit)
	}
	sent, _ := p.Last("request_user_input")
	action := sent.Params["post_action"].(map[string]any)
	if command := action["command"].([]any); len(command) != len(os.Args) || action["run_id"] != "run-1" {
		t.Errorf("post_action %v", action)
	}
	if got := asJSON(t, sent.Params["requests"]); got != `[{"input_type":"file","question":"Attach it"}]` {
		t.Errorf("a question of the caller's own goes as it is: %s", got)
	}
}

func TestAProgramWhoseFolderIsGoneCannotAsk(t *testing.T) {
	p, ctx := platform(t)
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	gone, err := os.MkdirTemp("", "gone")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(here) }()
	t.Setenv("PWD", "") // os.Getwd would answer from it
	if err := os.Chdir(gone); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	exit := ztest.CaptureExit(func() { userinput.RequestUserInput(ctx, nil) })
	if exit.Code != 1 || !strings.HasPrefix(exit.Stderr, "request_user_input failed: ") || exit.Stdout != "" || len(p.Requests()) != 0 {
		t.Fatalf("exit %+v after %d requests", exit, len(p.Requests()))
	}
}

// A failed question must not print the marker even when the exit does not end the program (a test
// that replaced it with one that returns).
func TestAFailedQuestionPrintsNoMarker(t *testing.T) {
	p, ctx := platform(t)
	p.Handle("request_user_input", func(ztest.Request) ztest.Reply { return ztest.HTTPError(409, "task closed") })
	var out, errOut strings.Builder
	var codes []int
	restore := proc.Replace(&out, &errOut, func(code int) { codes = append(codes, code) })
	defer restore()
	userinput.RequestUserInput(ctx, nil)
	if want := "request_user_input failed: HTTP 409 from " + p.Server.URL + "/actions: task closed\n"; out.String() != "" || errOut.String() != want || !reflect.DeepEqual(codes, []int{1}) {
		t.Errorf("stdout %q, stderr %q, exits %v", out.String(), errOut.String(), codes)
	}
}

func TestAPhaseGetsTheErrorAndACopyOfItsParams(t *testing.T) {
	p, ctx := platform(t)
	params := map[string]any{"checkpoint": "/s/state.json"}
	next := userinput.WithPostAction(userinput.RunWorkflow("Apply", "inv/", userinput.WorkflowParams(params)))
	params["checkpoint"] = "changed later"
	if err := userinput.RequestUserInputForPhase(ctx, nil, next); err != nil {
		t.Fatal(err)
	}
	sent, _ := p.Last("request_user_input")
	if got := asJSON(t, sent.Params); got != `{"post_action":{"code_directory_path":"inv/","type":"run_code_executor_workflow","workflow_name":"Apply","workflow_params":{"checkpoint":"/s/state.json"}},"requests":[]}` {
		t.Errorf("params %s", got)
	}
	p.Env[zampcontext.EnvExecutionHost] = "actions_hub"
	if err := userinput.RequestUserInputForPhase(ctx, nil, next); err == nil || !strings.Contains(err.Error(), "API host only") {
		t.Errorf("another host: %v", err)
	}
	if got := asJSON(t, userinput.AwaitingUserInput); got != `{"_awaiting_user_input":true}` {
		t.Errorf("AwaitingUserInput %s", got)
	}
}

// Python reads custom_input or text: what counts as nothing there gives the text.
func TestOwnWordsThatAreNothingGiveTheText(t *testing.T) {
	for custom, want := range map[string]string{`false`: "t", `0`: "t", `0.0`: "t", `""`: "t", `null`: "t", `[]`: "t", `{}`: "t", `"own"`: "own", `7`: "7"} {
		answer, err := userinput.ParseUserInput(`[{"custom_input": ` + custom + `, "text": "t"}]`)
		if err != nil {
			t.Fatal(err)
		}
		if got := answer.TextFor(0); got != want {
			t.Errorf("custom_input %s: %q, want %q", custom, got, want)
		}
	}
}

func TestReadingAnAnswer(t *testing.T) {
	answer, err := userinput.ParseUserInput(`{"responses": [{"response": {"selected_option": 5, "selected_options": [1, "b"]}}, {"response": "odd", "file_references": [null, "odd", {"path": ""}]}, {"selected_option": {"id": "x"}, "text": ["t"]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := answer.SelectedOptionFor(0); got != "5" {
		t.Errorf("an id that came as a number: %q", got)
	}
	if got := answer.SelectedOptionsFor(0); !reflect.DeepEqual(got, []string{"1", "b"}) {
		t.Errorf("selected options %q", got)
	}
	for _, index := range []int{-1, 1, 2, 3} {
		if answer.SelectedOptionFor(index) != "" || answer.TextFor(index) != "" || len(answer.SelectedOptionsFor(index)) != 0 || len(answer.FilePathsFor(index)) != 0 {
			t.Errorf("question %d has no answer and reads as one", index)
		}
	}
	if _, err := userinput.UserInputFrom(map[string]any{"_user_input": func() {}}); err == nil {
		t.Error("params that are not JSON must fail")
	}
	if answer, err := userinput.UserInputFrom(nil); answer != nil || err != nil {
		t.Errorf("no params: %v, %v", answer, err)
	}
}

func TestFilePathsAreReadyToOpen(t *testing.T) {
	t.Setenv("HOME", "/home/me/")
	root, err := user.Lookup("root")
	if err != nil {
		t.Skip("no root user to look up: ", err)
	}
	for path, want := range map[string]string{
		"u1/uploads/a.pdf":    "/home/u1/uploads/a.pdf",
		"/tmp/b.csv":          "/tmp/b.csv",
		"~/uploads/c.txt":     "/home/me/uploads/c.txt",
		"~":                   "/home/me",
		"~root/d.txt":         root.HomeDir + "/d.txt",
		"~no-such-user/e.txt": "~no-such-user/e.txt",
	} {
		answer, err := userinput.ParseUserInput(asJSON(t, []any{map[string]any{"file_references": []any{map[string]any{"path": path}}}}))
		if err != nil {
			t.Fatal(err)
		}
		if got := answer.FilePathsFor(0); !reflect.DeepEqual(got, []string{want}) {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}
