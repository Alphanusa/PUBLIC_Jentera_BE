package common

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/gofiber/fiber/v3/log"
)

// Levels used by Fiber's log API that slog does not define.
const (
	LevelTrace = slog.Level(-8)
	LevelFatal = slog.Level(12)
	LevelPanic = slog.Level(16)
)

// logLevel is shared by every handler, so LOG_LEVEL can be applied after the
// logger is already in use.
var logLevel = new(slog.LevelVar)

// InitLogger makes every log line a logfmt record on stdout, which Loki parses
// with `| logfmt`. Three sources end up in the same handler: slog itself, Fiber's
// log package (log.Info, log.Errorf, ... used across the modules) and the standard
// log package (used by goose). Call it first in main.
//
// To send logs somewhere else (a file, a log service), replace the handler with
// slog.SetDefault; Fiber's log calls follow automatically.
func InitLogger() {
	setLogOutput(os.Stdout)
	log.SetLogger(fiberSlog{})
}

func setLogOutput(w io.Writer) {
	slog.SetDefault(slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{
		Level:       logLevel,
		ReplaceAttr: replaceLevelName,
	})))
}

// SetLogLevel applies LOG_LEVEL: debug, info, warn or error.
func SetLogLevel(level string) error {
	switch strings.ToLower(level) {
	case "debug":
		logLevel.Set(slog.LevelDebug)
	case "info":
		logLevel.Set(slog.LevelInfo)
	case "warn":
		logLevel.Set(slog.LevelWarn)
	case "error":
		logLevel.Set(slog.LevelError)
	default:
		return fmt.Errorf("LOG_LEVEL must be debug, info, warn or error (got %q)", level)
	}
	return nil
}

// replaceLevelName prints the extra levels as TRACE, FATAL and PANIC instead of
// slog's default "DEBUG-4" and "ERROR+4".
func replaceLevelName(groups []string, a slog.Attr) slog.Attr {
	if a.Key != slog.LevelKey || len(groups) > 0 {
		return a
	}
	level, ok := a.Value.Any().(slog.Level)
	if !ok {
		return a
	}
	switch level {
	case LevelTrace:
		return slog.String(slog.LevelKey, "TRACE")
	case LevelFatal:
		return slog.String(slog.LevelKey, "FATAL")
	case LevelPanic:
		return slog.String(slog.LevelKey, "PANIC")
	}
	return a
}

// fiberSlog implements Fiber's log.AllLogger on top of slog, so existing
// log.Info / log.Errorf / log.Infow calls come out as logfmt with a source field.
type fiberSlog struct{}

func emit(level slog.Level, msg string, keysAndValues ...any) {
	ctx := context.Background()
	logger := slog.Default()
	if !logger.Enabled(ctx, level) {
		return
	}
	args := append([]any{slog.String("source", callerOutsideLogger())}, keysAndValues...)
	logger.Log(ctx, level, msg, args...)
}

// callerOutsideLogger returns file:line of the first caller that is neither this
// adapter nor Fiber's log package.
func callerOutsideLogger() string {
	var pcs [16]uintptr
	n := runtime.Callers(3, pcs[:]) // skip runtime.Callers, this function and emit
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if !strings.HasPrefix(frame.Function, "github.com/gofiber/fiber/v3/log.") &&
			!strings.Contains(frame.Function, "internal/common.fiberSlog.") {
			return fmt.Sprintf("%s:%d", filepath.Base(frame.File), frame.Line)
		}
		if !more {
			return "unknown"
		}
	}
}

// join formats Print-style arguments with spaces between them, like the previous logger.
func join(v []any) string {
	return strings.TrimSuffix(fmt.Sprintln(v...), "\n")
}

func (fiberSlog) Trace(v ...any) { emit(LevelTrace, join(v)) }
func (fiberSlog) Debug(v ...any) { emit(slog.LevelDebug, join(v)) }
func (fiberSlog) Info(v ...any)  { emit(slog.LevelInfo, join(v)) }
func (fiberSlog) Warn(v ...any)  { emit(slog.LevelWarn, join(v)) }
func (fiberSlog) Error(v ...any) { emit(slog.LevelError, join(v)) }
func (fiberSlog) Fatal(v ...any) { emit(LevelFatal, join(v)); os.Exit(1) }
func (fiberSlog) Panic(v ...any) {
	msg := join(v)
	emit(LevelPanic, msg)
	panic(msg)
}

func (fiberSlog) Tracef(format string, v ...any) { emit(LevelTrace, fmt.Sprintf(format, v...)) }
func (fiberSlog) Debugf(format string, v ...any) { emit(slog.LevelDebug, fmt.Sprintf(format, v...)) }
func (fiberSlog) Infof(format string, v ...any)  { emit(slog.LevelInfo, fmt.Sprintf(format, v...)) }
func (fiberSlog) Warnf(format string, v ...any)  { emit(slog.LevelWarn, fmt.Sprintf(format, v...)) }
func (fiberSlog) Errorf(format string, v ...any) { emit(slog.LevelError, fmt.Sprintf(format, v...)) }
func (fiberSlog) Fatalf(format string, v ...any) {
	emit(LevelFatal, fmt.Sprintf(format, v...))
	os.Exit(1)
}
func (fiberSlog) Panicf(format string, v ...any) {
	msg := fmt.Sprintf(format, v...)
	emit(LevelPanic, msg)
	panic(msg)
}

func (fiberSlog) Tracew(msg string, kv ...any) { emit(LevelTrace, msg, kv...) }
func (fiberSlog) Debugw(msg string, kv ...any) { emit(slog.LevelDebug, msg, kv...) }
func (fiberSlog) Infow(msg string, kv ...any)  { emit(slog.LevelInfo, msg, kv...) }
func (fiberSlog) Warnw(msg string, kv ...any)  { emit(slog.LevelWarn, msg, kv...) }
func (fiberSlog) Errorw(msg string, kv ...any) { emit(slog.LevelError, msg, kv...) }
func (fiberSlog) Fatalw(msg string, kv ...any) { emit(LevelFatal, msg, kv...); os.Exit(1) }
func (fiberSlog) Panicw(msg string, kv ...any) {
	emit(LevelPanic, msg, kv...)
	panic(msg)
}

// SetLevel maps Fiber's levels onto the shared slog level.
func (fiberSlog) SetLevel(level log.Level) {
	switch level {
	case log.LevelTrace:
		logLevel.Set(LevelTrace)
	case log.LevelDebug:
		logLevel.Set(slog.LevelDebug)
	case log.LevelInfo:
		logLevel.Set(slog.LevelInfo)
	case log.LevelWarn:
		logLevel.Set(slog.LevelWarn)
	case log.LevelError:
		logLevel.Set(slog.LevelError)
	case log.LevelFatal:
		logLevel.Set(LevelFatal)
	case log.LevelPanic:
		logLevel.Set(LevelPanic)
	}
}

func (fiberSlog) SetOutput(w io.Writer) { setLogOutput(w) }

func (l fiberSlog) WithContext(any) log.CommonLogger { return l }

// Logger returns the slog logger behind Fiber's log package.
func (fiberSlog) Logger() *slog.Logger { return slog.Default() }
