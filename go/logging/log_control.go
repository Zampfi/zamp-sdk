package logging

import (
	"context"
	"fmt"
	"strings"

	"github.com/Zampfi/zamp-sdk/go/v2/internal/pyjson"
	"github.com/Zampfi/zamp-sdk/go/v2/zampcontext"
)

// LogLevel is the severity of a line of the program's own, written as the word for it.
type LogLevel string

const (
	LogLevelDebug LogLevel = "debug"
	LogLevelInfo  LogLevel = "info"
	LogLevelError LogLevel = "error"
)

// Severity ranks a level (30 is free for a warning level). The words themselves would sort
// alphabetically, error before info.
func (l LogLevel) Severity() int {
	switch l {
	case LogLevelDebug:
		return 10
	case LogLevelInfo:
		return 20
	case LogLevelError:
		return 40
	}
	return 0
}

// parseLevel reads a level in any casing; anything else is an error with the Python SDK's text.
func parseLevel(value LogLevel) (LogLevel, error) {
	level := LogLevel(strings.ToLower(strings.TrimSpace(string(value))))
	if level.Severity() == 0 {
		return "", fmt.Errorf("%s is not a known log level (expected one of: debug, info, error)", pyjson.ReprString(string(value)))
	}
	return level, nil
}

// LoggingConfig is the logging rules of one run. Level and Enabled are for the lines the program
// emits, AutoActionLogs for the blocks the SDK shows for its action calls: silencing one never
// silences the other. Start from NewLoggingConfig: the zero value is not Python's default, it
// shows nothing.
type LoggingConfig struct {
	Level          LogLevel `json:"level"`
	Enabled        bool     `json:"enabled"`
	AutoActionLogs bool     `json:"auto_action_logs"`
}

// NewLoggingConfig is the default rules: lines from LogLevelInfo up, no blocks for action calls.
func NewLoggingConfig() LoggingConfig {
	return LoggingConfig{Level: LogLevelInfo, Enabled: true}
}

type configKey struct{}

// BindLoggingConfig sets the rules of the run that ctx belongs to, for a program that was handed
// them. Nil binds the defaults, so the environment is not read either way. A Level left empty, or
// one that is not a level, counts as the default.
func BindLoggingConfig(ctx context.Context, config *LoggingConfig) context.Context {
	bound := NewLoggingConfig()
	if config != nil {
		bound.Enabled, bound.AutoActionLogs = config.Enabled, config.AutoActionLogs
		if level, err := parseLevel(config.Level); err == nil {
			bound.Level = level
		}
	}
	return context.WithValue(ctx, configKey{}, bound)
}

// CurrentLoggingConfig is the rules in force: what was bound or configured on ctx, else what
// ZAMP_LOG_LEVEL, ZAMP_LOG_ENABLED and ZAMP_AUTO_ACTION_LOGS say. Each variable is read on its own,
// and one that cannot be read costs that field alone, which keeps its default.
func CurrentLoggingConfig(ctx context.Context) LoggingConfig {
	if config, ok := ctx.Value(configKey{}).(LoggingConfig); ok {
		return config
	}
	getenv := zampcontext.Env(ctx)
	config := NewLoggingConfig()
	if level, err := parseLevel(LogLevel(getenv(zampcontext.EnvLogLevel))); err == nil {
		config.Level = level
	}
	config.Enabled = flag(getenv(zampcontext.EnvLogEnabled), config.Enabled)
	config.AutoActionLogs = flag(getenv(zampcontext.EnvAutoActionLogs), config.AutoActionLogs)
	return config
}

// flag reads a boolean variable; anything but the four words Python reads keeps the fallback.
func flag(value string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true":
		return true
	case "0", "false":
		return false
	}
	return fallback
}

type enabledOption bool

// Enabled false silences every line of the program's own, whatever its level.
func Enabled(enabled bool) ConfigureOption { return enabledOption(enabled) }

func (o enabledOption) configure(config *LoggingConfig) error {
	config.Enabled = bool(o)
	return nil
}

func (o LevelOption) configure(config *LoggingConfig) error {
	level, err := parseLevel(LogLevel(o))
	if err == nil {
		config.Level = level
	}
	return err
}

// ConfigureLogging changes what the program's own lines do, and returns the context that carries
// the change. It takes Level and Enabled; one that is not given stays as it was. An unknown level is
// an error, and ctx comes back unchanged.
func ConfigureLogging(ctx context.Context, opts ...ConfigureOption) (context.Context, error) {
	if len(opts) == 0 {
		return ctx, nil // the environment still decides
	}
	config := CurrentLoggingConfig(ctx)
	for _, opt := range opts {
		if err := opt.configure(&config); err != nil {
			return ctx, err
		}
	}
	return BindLoggingConfig(ctx, &config), nil
}

// ConfigureAutoActionLogs turns the blocks the SDK shows for action calls on or off, whatever the
// run was started with, and returns the context that carries the change. The program's own lines
// stay as they are.
func ConfigureAutoActionLogs(ctx context.Context, enabled bool) context.Context {
	config := CurrentLoggingConfig(ctx)
	config.AutoActionLogs = enabled
	return BindLoggingConfig(ctx, &config)
}

func shouldEmit(ctx context.Context, level LogLevel) bool {
	config := CurrentLoggingConfig(ctx)
	return config.Enabled && level.Severity() >= config.Level.Severity()
}
