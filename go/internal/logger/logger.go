// Package logger is the logger that every line the SDK itself writes goes through.
package logger

import (
	"log/slog"

	zamp "github.com/Zampfi/zamp-sdk/go/v2"
)

// version is added to every SDK log line as sdk_version.
var version = slog.String("sdk_version", zamp.Version())

// Default is log/slog's default logger with the SDK's version on each line. Ask for it at each
// line: the program may set another default at any time.
func Default() *slog.Logger { return slog.Default().With(version) }
