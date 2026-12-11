package k8s

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type loggerSuite struct{ suite.Suite }

func TestLoggerSuite(t *testing.T) { suite.Run(t, new(loggerSuite)) }

func (s *loggerSuite) TestFormatEvent() {
	s.Equal(`ts=2026-12-11T17:40:01.123Z level=INFO event="serving MCP Streamable HTTP on http://127.0.0.1:9090/mcp"`,
		formatEvent(oplogStart, LevelInfo, "serving MCP Streamable HTTP on http://127.0.0.1:9090/mcp"))
	s.Equal(`ts=2026-12-11T17:40:01.123Z level=ERROR event=boom`, formatEvent(oplogStart, LevelError, "boom"))
}

func (s *loggerSuite) TestFormatEventNeverSplitsLine() {
	line := formatEvent(oplogStart, LevelWarn, "a\nb\u2028c \"d\"")
	s.Equal(1, len(strings.Split(line, "\n")))
	s.Contains(line, `event="a\nb\u2028c \"d\""`)
}

func (s *loggerSuite) TestEventAndEventfWriteOneLineEach() {
	var out syncBuf
	l := NewLogger(&out)
	l.now = func() time.Time { return oplogStart }
	l.Event(LevelInfo, "started")
	l.Eventf(LevelWarn, "%s is exposed on port %d", "0.0.0.0", 8080)
	s.Equal("ts=2026-12-11T17:40:01.123Z level=INFO event=started\n"+
		`ts=2026-12-11T17:40:01.123Z level=WARN event="0.0.0.0 is exposed on port 8080"`+"\n", out.String())
}

func (s *loggerSuite) TestSetOutputRedirectsLaterLines() {
	var first, second syncBuf
	l := NewLogger(&first)
	l.Event(LevelInfo, "one")
	l.SetOutput(&second)
	l.Event(LevelInfo, "two")
	s.Contains(first.String(), "event=one")
	s.NotContains(first.String(), "event=two")
	s.Contains(second.String(), "event=two")
}

func (s *loggerSuite) TestConcurrentEventsAreWholeLines() {
	var out syncBuf
	l := NewLogger(&out)
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.Event(LevelInfo, "message")
		}()
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	s.Len(lines, 30)
	for _, line := range lines {
		s.Regexp(`^ts=\S+Z level=INFO event=message$`, line)
	}
}

func (s *loggerSuite) TestFailingWriterIsIgnored() {
	l := NewLogger(failingWriter{})
	s.NotPanics(func() { l.Event(LevelError, "lost") })
}
