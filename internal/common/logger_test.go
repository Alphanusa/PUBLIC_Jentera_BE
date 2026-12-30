package common

import (
	"bytes"
	stdlog "log"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3/log"
)

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	InitLogger()
	setLogOutput(&buf)
	logLevel.Set(0) // info
	t.Cleanup(func() { setLogOutput(&bytes.Buffer{}) })
	return &buf
}

func TestFiberLogCallsBecomeLogfmt(t *testing.T) {
	buf := captureLogs(t)

	log.Info("Database", "connection established")
	log.Errorw("Internal server error", "request_id", "abc-123", "error", "boom")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2:\n%s", len(lines), buf)
	}
	for _, want := range []string{`level=INFO`, `msg="Database connection established"`, `source=logger_test.go:`} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("line %q does not contain %q", lines[0], want)
		}
	}
	for _, want := range []string{`level=ERROR`, `request_id=abc-123`, `error=boom`} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("line %q does not contain %q", lines[1], want)
		}
	}
}

func TestStdlibLogGoesThroughSlog(t *testing.T) {
	buf := captureLogs(t)

	stdlog.Printf("OK   %s", "20250604151546_create_users_table.sql") // what goose writes

	if !strings.Contains(buf.String(), `level=INFO msg="OK   20250604151546_create_users_table.sql"`) {
		t.Errorf("standard log output not routed through slog: %q", buf)
	}
}

func TestLogLevel(t *testing.T) {
	buf := captureLogs(t)

	if err := SetLogLevel("warn"); err != nil {
		t.Fatal(err)
	}
	log.Info("hidden")
	log.Warn("shown")
	log.Trace("hidden too")
	if strings.Contains(buf.String(), "hidden") || !strings.Contains(buf.String(), "shown") {
		t.Errorf("warn level filtered wrongly: %q", buf)
	}

	if err := SetLogLevel("verbose"); err == nil {
		t.Error("SetLogLevel(verbose) should fail")
	}
}

func TestExtraLevelNames(t *testing.T) {
	buf := captureLogs(t)

	logLevel.Set(LevelTrace)
	log.Trace("tiny detail")
	if !strings.Contains(buf.String(), "level=TRACE") {
		t.Errorf("trace level printed as %q", buf)
	}
}
