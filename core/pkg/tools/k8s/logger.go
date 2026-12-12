package k8s

import (
	"fmt"
	"io"
	"sync"
	"time"
)

// LogLevel is the severity of a log line.
type LogLevel string

// Log levels. INFO is normal operation, WARN a condition that needs attention
// but did not stop the server (including a failed tool call), ERROR a fault of
// the server itself.
const (
	LevelInfo  LogLevel = "INFO"
	LevelWarn  LogLevel = "WARN"
	LevelError LogLevel = "ERROR"
)

// Logger writes logfmt lines, one per entry, to a single writer. All server
// output (startup, warnings, shutdown, operations) goes through one Logger so
// that lines share one format and are never interleaved mid-line. It is safe
// for concurrent use.
//
// A message line has the form
//
//	ts=<UTC RFC3339 ms> level=<INFO|WARN|ERROR> event="<message>"
type Logger struct {
	mu  sync.Mutex
	w   io.Writer
	now func() time.Time
}

// NewLogger returns a Logger that writes to w.
func NewLogger(w io.Writer) *Logger {
	return &Logger{w: w, now: time.Now}
}

// SetOutput redirects subsequent lines to w.
func (l *Logger) SetOutput(w io.Writer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.w = w
}

// Event logs a message at the given level.
func (l *Logger) Event(level LogLevel, event string) {
	l.write(formatEvent(l.now(), level, event))
}

// Eventf logs a formatted message at the given level.
func (l *Logger) Eventf(level LogLevel, format string, args ...any) {
	l.Event(level, fmt.Sprintf(format, args...))
}

// write emits one line; a failing writer must not fail the caller.
func (l *Logger) write(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = io.WriteString(l.w, line+"\n")
}

// formatEvent renders a message line (without trailing newline).
func formatEvent(ts time.Time, level LogLevel, event string) string {
	return joinFields([]opField{
		{"ts", ts.UTC().Format(opLogTimeFormat)},
		{"level", string(level)},
		{"event", event},
	})
}
