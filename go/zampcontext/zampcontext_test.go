package zampcontext

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func envCtx(env map[string]string) context.Context {
	return WithEnv(context.Background(), func(k string) string { return env[k] })
}

func full() map[string]string {
	return map[string]string{
		EnvChannelType: "task", EnvChannelId: "{6F9619FF-8B86-D011-B42D-00C04FC964FF}", EnvStreamingId: "s",
		EnvMessageId: "m", EnvToolCallId: "t", EnvRunId: "r",
	}
}

func TestChannelContextAllOrNone(t *testing.T) {
	cc := ResolveChannelContext(envCtx(full()))
	if cc == nil || cc.ChannelId != "6f9619ff-8b86-d011-b42d-00c04fc964ff" {
		t.Fatalf("got %+v", cc)
	}
	b, _ := json.Marshal(cc)
	if string(b) != `{"channel_type":"task","channel_id":"6f9619ff-8b86-d011-b42d-00c04fc964ff","streaming_id":"s","message_id":"m","tool_call_id":"t","run_id":"r"}` {
		t.Errorf("json %s", b)
	}
	e := full()
	e[EnvToolExecutionMode] = "async"
	if b, _ := json.Marshal(ResolveChannelContext(envCtx(e))); !strings.HasSuffix(string(b), `,"tool_execution_mode":"async"}`) {
		t.Errorf("async not sent: %s", b)
	}
	for _, drop := range []string{EnvChannelType, EnvRunId} {
		e := full()
		delete(e, drop)
		if ResolveChannelContext(envCtx(e)) != nil {
			t.Errorf("partial context without %s resolved", drop)
		}
	}
	e = full()
	for _, bad := range []string{"not-a-uuid", "urn:uuid:6f9619ff8b86d011b42d00c04fc964ff", "{6f9619ff8b86d011b42d00c04fc964ff}", "6f9619ff-8b86d011-b42d-00c04fc964ff", " 6f9619ff-8b86-d011-b42d-00c04fc964ff"} {
		e[EnvChannelId] = bad
		if ResolveChannelContext(envCtx(e)) != nil {
			t.Errorf("bad uuid %q resolved", bad)
		}
	}
	e = full()
	e[EnvToolExecutionMode] = "later"
	if ResolveChannelContext(envCtx(e)) != nil {
		t.Error("bad mode resolved")
	}
}

func TestExecutionHost(t *testing.T) {
	if h, err := CurrentExecutionHost(envCtx(nil)); h != ExecutionHostApi || err != nil {
		t.Errorf("default %v %v", h, err)
	}
	if h, _ := CurrentExecutionHost(envCtx(map[string]string{EnvExecutionHost: " Actions_Hub "})); h != ExecutionHostActionsHub {
		t.Errorf("got %v", h)
	}
	_, err := CurrentExecutionHost(envCtx(map[string]string{EnvExecutionHost: "lambda"}))
	if err == nil || err.Error() != "ZAMP_SDK_EXECUTION_HOST='lambda' is not a known execution host (expected one of: actions_hub, api)" {
		t.Errorf("err %v", err)
	}
}

func TestBranchEvalMock(t *testing.T) {
	ctx := envCtx(map[string]string{EnvDbBranchMode: "copy"})
	if len(CurrentBranchContext(ctx)) != 0 {
		t.Error("mode without branch")
	}
	ctx = envCtx(map[string]string{EnvBranchId: "b1", EnvEnvironment: "dev", EnvEvalTrialId: "tr", EnvMockCaseId: "mc"})
	if got := CurrentBranchContext(ctx); len(got) != 2 || got["branch_id"] != "b1" || got["environment"] != "dev" {
		t.Errorf("branch %v", got)
	}
	if CurrentEvalTrialId(ctx) != "tr" || CurrentMockCaseId(ctx) != "mc" {
		t.Error("eval/mock")
	}
	if got := ResolveContext(envCtx(map[string]string{EnvRunId: "r", EnvMessageId: ""})); len(got) != 1 || got["run_id"] != "r" {
		t.Errorf("resolve %v", got)
	}
}
