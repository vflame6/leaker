package logger

import (
	"bytes"
	"strings"
	"testing"
)

func TestMessagesAboveMaxLevelSuppressed(t *testing.T) {
	var buf bytes.Buffer
	l := New(LevelWarning, &buf)

	l.Debug("should not appear")
	l.Info("should not appear either")

	if buf.Len() != 0 {
		t.Fatalf("expected no output, got: %q", buf.String())
	}
}

func TestMessagesAtOrBelowMaxLevelWritten(t *testing.T) {
	var buf bytes.Buffer
	l := New(LevelInfo, &buf)

	l.Info("hello")
	l.Warn("world")
	l.Error("oops")

	out := buf.String()
	if !strings.Contains(out, "hello") {
		t.Errorf("expected 'hello' in output, got: %q", out)
	}
	if !strings.Contains(out, "world") {
		t.Errorf("expected 'world' in output, got: %q", out)
	}
	if !strings.Contains(out, "oops") {
		t.Errorf("expected 'oops' in output, got: %q", out)
	}
}

func TestLevelPrefixesInOutput(t *testing.T) {
	tests := []struct {
		name     string
		logFunc  func(l *Logger, msg string)
		expected string
	}{
		{"error", func(l *Logger, msg string) { l.Errorf("%s", msg) }, "[ERR]"},
		{"warn", func(l *Logger, msg string) { l.Warnf("%s", msg) }, "[WARN]"},
		{"info", func(l *Logger, msg string) { l.Infof("%s", msg) }, "[INFO]"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			l := New(LevelVerbose, &buf)
			l.SetNoColor(true)
			tt.logFunc(l, "testmsg")
			if !strings.Contains(buf.String(), tt.expected) {
				t.Errorf("expected prefix %q in output %q", tt.expected, buf.String())
			}
		})
	}
}

func TestFailfPrintsAtFatalLevelWithoutExiting(t *testing.T) {
	var buf bytes.Buffer
	l := New(LevelFatal, &buf) // what -q sets
	l.SetNoColor(true)
	l.Failf("config error: %s", "missing key")
	if got := buf.String(); got != "[FATAL] config error: missing key\n" {
		t.Errorf("output = %q", got)
	}
}
