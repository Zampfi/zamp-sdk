package zampcontext

import (
	"context"
	"fmt"
	"strings"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
)

// ExecutionHost is what the process runs in, which decides where its actions go.
type ExecutionHost string

const (
	// ExecutionHostApi: no local orchestrator; actions go to the Zamp API. The default, and the
	// only host the Go SDK runs on.
	ExecutionHostApi ExecutionHost = "api"
	// ExecutionHostActionsHub: a host that runs actions in-process, which only the platform's own
	// workers are. The Go SDK refuses to run a call on it.
	ExecutionHostActionsHub ExecutionHost = "actions_hub"
)

// CurrentExecutionHost reads ZAMP_SDK_EXECUTION_HOST, defaulting to ExecutionHostApi. An unknown
// value is an error, not the default, so that a typo does not pass unseen.
func CurrentExecutionHost(ctx context.Context) (ExecutionHost, error) {
	raw := Env(ctx)(EnvExecutionHost)
	if strings.TrimSpace(raw) == "" {
		return ExecutionHostApi, nil
	}
	switch h := ExecutionHost(strings.ToLower(strings.TrimSpace(raw))); h {
	case ExecutionHostApi, ExecutionHostActionsHub:
		return h, nil
	}
	return "", fmt.Errorf("%s=%s is not a known execution host (expected one of: %s, %s)",
		EnvExecutionHost, pyjson.ReprString(raw), ExecutionHostActionsHub, ExecutionHostApi)
}
