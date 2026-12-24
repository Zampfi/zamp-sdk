package userinput

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/user"
	"strings"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/logger"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/proc"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/wire"
)

// UserInputResponse is the person's answer: one entry per question, in the order asked, as the
// platform sent it (numbers as json.Number). The methods take a question's index; for a question
// that was not asked, or not answered that way, they give the empty value (Python: None).
type UserInputResponse struct {
	Responses []map[string]any `json:"responses"`
}

// ParseUserInput reads the answer that the platform put after a flag on the re-run. An empty value
// is nil: the first run, not answered yet. So is a value that is not JSON, with a warning in the
// log. JSON that is not an answer is an error.
func ParseUserInput(value string) (*UserInputResponse, error) {
	if value == "" {
		return nil, nil
	}
	var answer any
	if err := pyjson.Unmarshal([]byte(value), &answer); err != nil {
		logger.Default().Warn("parse_user_input: value is not valid JSON", "error", err)
		return nil, nil
	}
	object, _ := answer.(map[string]any)
	if responses, ok := object["responses"]; ok {
		return newResponse(responses)
	}
	if list, ok := answer.([]any); ok {
		return newResponse(list)
	}
	return newResponse([]any{answer})
}

// UserInputFrom is the answer that started this workflow phase, read from the params it was started
// with, or nil when no answer did.
func UserInputFrom(workflowParams map[string]any) (*UserInputResponse, error) {
	// Through JSON, so that it reads the same whatever Go types the params have.
	raw, err := pyjson.Marshal(workflowParams[wire.UserInputWorkflowParamsKey])
	if err != nil {
		return nil, fmt.Errorf("reading the answer in the workflow params: %w", err)
	}
	var payload any
	if err := pyjson.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("reading the answer in the workflow params: %w", err)
	}
	if object, ok := payload.(map[string]any); ok {
		return newResponse(object["responses"])
	}
	return nil, nil
}

func newResponse(responses any) (*UserInputResponse, error) {
	answer := &UserInputResponse{Responses: []map[string]any{}}
	if !pyjson.TruthyValue(responses) {
		return answer, nil
	}
	list, ok := responses.([]any)
	if !ok {
		return nil, errors.New("the answer is not a list of objects")
	}
	for i, item := range list {
		response, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("the answer is not a list of objects: item %d is not one", i)
		}
		answer.Responses = append(answer.Responses, response)
	}
	return answer, nil
}

// SelectedOptionFor is the id of the option chosen for a SelectOne question.
func (u *UserInputResponse) SelectedOptionFor(index int) string {
	return text(u.response(index)["selected_option"])
}

// SelectedOptionsFor is the ids of the options chosen for a MultipleChoice question.
func (u *UserInputResponse) SelectedOptionsFor(index int) []string {
	out := []string{}
	chosen, _ := u.response(index)["selected_options"].([]any)
	for _, id := range chosen {
		out = append(out, text(id))
	}
	return out
}

// TextFor is what the person wrote: the answer to a TextInput question, or their own words instead
// of an option.
func (u *UserInputResponse) TextFor(index int) string {
	response := u.response(index)
	if custom := response["custom_input"]; pyjson.TruthyValue(custom) {
		return text(custom)
	}
	return text(response["text"])
}

// FilesFor is the files the person attached, each {"path", "name"} as the platform sent it. To open
// them, FilePathsFor has the paths.
func (u *UserInputResponse) FilesFor(index int) []map[string]any {
	out := []map[string]any{}
	files, _ := u.item(index)["file_references"].([]any)
	for _, file := range files {
		if f, ok := file.(map[string]any); ok {
			out = append(out, f)
		}
	}
	return out
}

// FilePathsFor is the absolute paths of the files the person attached. The platform gives a path
// under the folder of all homes ("<user>/uploads/f.pdf"), which is "/home/<user>/uploads/f.pdf".
func (u *UserInputResponse) FilePathsFor(index int) []string {
	out := []string{}
	for _, file := range u.FilesFor(index) {
		if path := text(file["path"]); path != "" {
			out = append(out, resolveSandboxPath(path))
		}
	}
	return out
}

func (u *UserInputResponse) item(index int) map[string]any {
	if index < 0 || index >= len(u.Responses) {
		return nil
	}
	return u.Responses[index]
}

// response is what a question was answered with: the item's "response", else the item itself.
func (u *UserInputResponse) response(index int) map[string]any {
	item := u.item(index)
	if response, ok := item["response"].(map[string]any); ok && len(response) > 0 {
		return response
	}
	return item
}

// text is a scalar of the answer as text, so that an option whose id is a number is still found. An
// object, a list or null has none.
func text(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number, bool:
		return fmt.Sprint(v)
	}
	return ""
}

func resolveSandboxPath(path string) string {
	switch {
	case strings.HasPrefix(path, "~"):
		return expandUser(path)
	case strings.HasPrefix(path, "/"):
		return path
	}
	return "/home/" + path
}

// expandUser is Python's os.path.expanduser: "~" is this user's home and "~name" that user's. A
// path whose home is not known stays as it is.
func expandUser(path string) string {
	name, _, _ := strings.Cut(path[1:], "/")
	home, err := homeOf(name)
	if err != nil {
		return path
	}
	return strings.TrimRight(home, "/") + path[1+len(name):]
}

func homeOf(name string) (string, error) {
	if name == "" {
		return proc.HomeDir()
	}
	u, err := user.Lookup(name)
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}
