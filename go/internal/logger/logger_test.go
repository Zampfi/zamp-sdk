package logger_test

import (
	"context"
	"log/slog"
	"testing"

	zamp "github.com/Zampfi/zamp-sdk/go/v2"
	"github.com/Zampfi/zamp-sdk/go/v2/internal/logger"
)

// recorder keeps the messages it gets, each with the attributes bound to its logger.
type recorder struct {
	slog.Handler
	bound []slog.Attr
	lines *[]string
}

func (r recorder) WithAttrs(attrs []slog.Attr) slog.Handler {
	r.bound = append(r.bound, attrs...)
	return r
}

func (r recorder) Handle(_ context.Context, line slog.Record) error {
	text := line.Message
	for _, attr := range r.bound {
		text += " " + attr.String()
	}
	*r.lines = append(*r.lines, text)
	return nil
}

// The program may set its logger at any time, so each line goes to the default of its own moment.
func TestLinesCarryTheVersionAndGoToTheDefaultLoggerOfTheMoment(t *testing.T) {
	previous := slog.Default()
	defer slog.SetDefault(previous)
	for _, message := range []string{"first", "second"} {
		var lines []string
		slog.SetDefault(slog.New(recorder{Handler: previous.Handler(), lines: &lines}))
		logger.Default().Warn(message)
		if want := message + " sdk_version=" + zamp.Version(); len(lines) != 1 || lines[0] != want {
			t.Errorf("got %q, want %q", lines, want)
		}
	}
}
