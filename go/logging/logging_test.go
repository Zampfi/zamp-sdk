package logging_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"strings"
	"testing"

	zamp "github.com/Zampfi/zamp-sdk/go/v2"
	"github.com/Zampfi/zamp-sdk/go/v2/logging"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
	"github.com/Zampfi/zamp-sdk/go/v2/ztest"
)

// platform is a stub that takes every block, and the context of a run on it.
func platform(t *testing.T) (*ztest.Platform, context.Context) {
	p := ztest.New(t)
	p.Handle("emit_log", func(ztest.Request) ztest.Reply { return ztest.OK("shown") })
	return p, p.Context(context.Background())
}

func lastBlock(t *testing.T, p *ztest.Platform) map[string]any {
	t.Helper()
	sent, ok := p.Last("emit_log")
	if !ok {
		t.Fatal("no block was sent")
	}
	return sent.Params["block"].(map[string]any)
}

// printed collects what goes to log/slog's default logger, down to its debug lines. The SDK's version
// reads V.
func printed(t *testing.T) *bytes.Buffer {
	var out bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			switch {
			case a.Key == slog.TimeKey:
				return slog.Attr{}
			case a.Key == "sdk_version" && a.Value.String() == zamp.Version():
				return slog.String(a.Key, "V")
			}
			return a
		}})))
	return &out
}

func TestAShownLineIsPrintedAndAHiddenOneIsNot(t *testing.T) {
	_, ctx := platform(t)
	debug, err := logging.ConfigureLogging(ctx, logging.Level("debug"))
	if err != nil {
		t.Fatal(err)
	}
	silent, err := logging.ConfigureLogging(ctx, logging.Enabled(false))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		ctx  context.Context
		want string
	}{
		"default": {ctx, "level=INFO msg=emit_text sdk_version=V content=a\nlevel=INFO msg=emit_info sdk_version=V content=b\nlevel=WARN msg=emit_error sdk_version=V content=d\n"},
		"debug":   {debug, "level=INFO msg=emit_text sdk_version=V content=a\nlevel=INFO msg=emit_info sdk_version=V content=b\nlevel=DEBUG msg=emit_debug sdk_version=V content=c\nlevel=WARN msg=emit_error sdk_version=V content=d\n"},
		"silent":  {silent, ""},
	} {
		out := printed(t)
		logging.EmitText(c.ctx, "a")
		logging.EmitInfo(c.ctx, "b")
		logging.EmitDebug(c.ctx, "c")
		logging.EmitError(c.ctx, "d")
		if out.String() != c.want {
			t.Errorf("%s: printed\n%swant\n%s", name, out, c.want)
		}
	}
}

func TestAFailedEmitIsPrintedAndNothingAboutToolBlocksIs(t *testing.T) {
	p, ctx := platform(t)
	out := printed(t)
	id := logging.EmitToolUse(ctx, "pay", logging.Input(map[string]any{"iban": "secret"}))
	logging.EmitToolResult(ctx, id, "secret too", logging.Name("pay"))
	if out.Len() != 0 {
		t.Errorf("a tool block is only for the live message, printed %s", out)
	}
	p.Handle("emit_log", func(ztest.Request) ztest.Reply { return ztest.Failed("down") })
	if got := logging.EmitToolUse(ctx, "pay", logging.Id("mine")); got != "mine" {
		t.Errorf("id %q", got)
	}
	if out.String() != "level=WARN msg=\"emit_log failed\" sdk_version=V error=down\n" {
		t.Errorf("printed %s", out)
	}
}

func TestEmitLogFillsInTheBlockItIsGiven(t *testing.T) {
	p, ctx := platform(t)
	p.Env[zampcontext.EnvToolCallId] = "tool-1"
	text := "x"
	block := &logging.TextContentBlock{Content: &text}
	if r := logging.EmitLog(ctx, block); !r.Ok || string(r.Result) != `"shown"` || r.Error != "" {
		t.Fatalf("result %+v", r)
	}
	if block.ParentBlockId == nil || *block.ParentBlockId != "tool-1" || !*block.IsComplete || block.Type != logging.ContentBlockTypeText {
		t.Errorf("the block is filled in as Python's is: %+v", block)
	}
	mine, running := "mine", false
	logging.EmitLog(ctx, &logging.TextContentBlock{ContentBlockBase: logging.ContentBlockBase{ParentBlockId: &mine, IsComplete: &running}})
	if sent := lastBlock(t, p); sent["parent_block_id"] != "mine" || sent["is_complete"] != false || sent["content"] != nil {
		t.Errorf("what the caller set stays: %v", sent)
	}
}

func TestEmitLogOfNoBlockIsAFailedEmit(t *testing.T) {
	p, ctx := platform(t)
	var noText *logging.TextContentBlock
	for name, block := range map[string]logging.ContentBlock{"nil": nil, "a nil pointer": noText} {
		if r := logging.EmitLog(ctx, block); r.Ok || r.Error != "there is no block to emit: it is nil" || len(p.Calls()) != 0 {
			t.Errorf("%s: %+v after %v", name, r, p.Calls())
		}
	}
}

func TestEmitLogRefusesAnUnknownLevel(t *testing.T) {
	p, ctx := platform(t)
	r := logging.EmitLog(ctx, &logging.TextContentBlock{}, logging.Level("warning"))
	if r.Ok || r.Error != "'warning' is not a known log level (expected one of: debug, info, error)" || len(p.Calls()) != 0 {
		t.Errorf("%+v after %v", r, p.Calls())
	}
}

func TestInputThatJSONCannotHoldIsNotSent(t *testing.T) {
	p, ctx := platform(t)
	out := printed(t)
	id := logging.EmitToolUse(ctx, "pay", logging.Input(map[string]any{"f": func() {}}))
	if !strings.HasPrefix(id, "emit_") || len(p.Calls()) != 0 || !strings.Contains(out.String(), "sdk_version=V error=\"encoding the input of pay: json: unsupported type: func()") {
		t.Errorf("id %q, calls %v, printed %s", id, p.Calls(), out)
	}
}

func TestToolResultsReadAsPythonWritesThem(t *testing.T) {
	p, ctx := platform(t)
	var noMap map[string]any
	for _, c := range []struct {
		content any
		want    string
	}{
		{nil, "Success (no output)"},
		{noMap, "Success (no output)"},
		{"plain <text>", "plain <text>"},
		{42, "42"},
		{2.5, "2.5"},
		{false, "False"},
		{[]int{}, "[]"},
		{[]any{1, "é"}, "[\n  1,\n  \"\\u00e9\"\n]"},
		{struct {
			B string `json:"b"`
			A int    `json:"a"`
		}{"<x>", 1}, "{\n  \"b\": \"<x>\",\n  \"a\": 1\n}"},
		{json.RawMessage(`{"n":2.0}`), "{\n  \"n\": 2.0\n}"},
		{json.RawMessage(`{"score":1e999}`), "{\n  \"score\": Infinity\n}"},
		{errors.New("it broke"), "it broke"},
		{[]byte("two\nlines, é"), "two\nlines, é"},
		{[]byte{0xff, 0x00}, "/wA="},
		{map[string]float64{"a": math.NaN()}, "map[a:NaN]"},
		{complex(1, 2), "(1+2i)"}, // JSON has no form for it
	} {
		logging.EmitToolResult(ctx, "id", c.content)
		if got := lastBlock(t, p)["content"]; got != c.want {
			t.Errorf("%#v reads %q, want %q", c.content, got, c.want)
		}
	}
}

func TestTheRulesInForce(t *testing.T) {
	defaults := logging.LoggingConfig{Level: "info", Enabled: true}
	if got := logging.NewLoggingConfig(); got != defaults {
		t.Errorf("defaults %+v", got)
	}
	env := func(level, enabled, auto string) context.Context {
		vars := map[string]string{zampcontext.EnvLogLevel: level, zampcontext.EnvLogEnabled: enabled, zampcontext.EnvAutoActionLogs: auto}
		return zampcontext.WithEnv(context.Background(), func(key string) string { return vars[key] })
	}
	set := env("debug", "false", "1")
	configured, err := logging.ConfigureLogging(set, logging.Level(" Error "))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		ctx  context.Context
		want logging.LoggingConfig
	}{
		"nothing set":                  {env("", "", ""), defaults},
		"each variable":                {set, logging.LoggingConfig{Level: "debug", Enabled: false, AutoActionLogs: true}},
		"any casing":                   {env(" DEBUG ", "TRUE", " True "), logging.LoggingConfig{Level: "debug", Enabled: true, AutoActionLogs: true}},
		"unreadable ones are left out": {env("chatty", "2", "true"), logging.LoggingConfig{Level: "info", Enabled: true, AutoActionLogs: true}},
		"a level alone":                {configured, logging.LoggingConfig{Level: "error", Enabled: false, AutoActionLogs: true}},
		"auto logs alone":              {logging.ConfigureAutoActionLogs(set, false), logging.LoggingConfig{Level: "debug", Enabled: false}},
		"bound":                        {logging.BindLoggingConfig(set, &logging.LoggingConfig{Level: "ERROR", Enabled: true}), logging.LoggingConfig{Level: "error", Enabled: true}},
		"bound without a level":        {logging.BindLoggingConfig(set, &logging.LoggingConfig{Enabled: true}), defaults},
		"bound to nothing":             {logging.BindLoggingConfig(set, nil), defaults},
	} {
		if got := logging.CurrentLoggingConfig(c.ctx); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	if same, err := logging.ConfigureLogging(set); err != nil || same != set {
		t.Errorf("no option changes nothing: %v", err)
	}
	if same, err := logging.ConfigureLogging(set, logging.Level(""), logging.Enabled(true)); err == nil || same != set {
		t.Errorf("a refused level changes nothing: %v", err)
	}
}
