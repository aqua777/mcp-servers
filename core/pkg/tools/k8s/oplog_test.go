package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type oplogSuite struct{ suite.Suite }

func TestOplogSuite(t *testing.T) { suite.Run(t, new(oplogSuite)) }

var oplogStart = time.Date(2026, 12, 11, 18, 40, 1, 123_000_000, time.FixedZone("X", 3600))

func (s *oplogSuite) TestFormatListWithSelectors() {
	line := formatOperation(oplogStart, 12345*time.Microsecond+300*time.Nanosecond, ToolGet,
		json.RawMessage(`{"verbosity":"standard","resource":"pods","namespace":"kube-system","labelSelector":"app=web,tier!=db","fieldSelector":"status.phase=Running","limit":5}`), "")
	s.Equal(`ts=2026-12-11T17:40:01.123Z level=INFO op=get namespace=kube-system resource=pods labelSelector="app=web,tier!=db" fieldSelector="status.phase=Running" limit=5 verbosity=standard duration=12.345ms status=OK`, line)
}

func (s *oplogSuite) TestFormatAllNamespaces() {
	line := formatOperation(oplogStart, time.Millisecond, ToolTop,
		json.RawMessage(`{"verbosity":"full","resource":"pods","allNamespaces":true,"namespace":"ignored"}`), "")
	s.Contains(line, "op=top namespace=ALL resource=pods ")
	s.NotContains(line, "ignored")
}

func (s *oplogSuite) TestFormatClusterScopedHasNoNamespace() {
	line := formatOperation(oplogStart, time.Millisecond, ToolGet, json.RawMessage(`{"verbosity":"minimal","resource":"nodes","name":"n1"}`), "")
	s.Contains(line, "namespace=- resource=nodes name=n1 verbosity=minimal")
}

func (s *oplogSuite) TestFormatLogsUsesPodAsResource() {
	line := formatOperation(oplogStart, time.Second, ToolLogs,
		json.RawMessage(`{"verbosity":"standard","namespace":"ns","pod":"p-1","container":"app","tailLines":10,"sinceSeconds":60,"previous":true,"timestamps":true}`), "")
	s.Contains(line, "namespace=ns resource=pod name=p-1 container=app tailLines=10 sinceSeconds=60 previous=true timestamps=true verbosity=standard duration=1s")
}

func (s *oplogSuite) TestFormatAPIResourcesFilters() {
	line := formatOperation(oplogStart, time.Millisecond, ToolAPIResource,
		json.RawMessage(`{"verbosity":"minimal","apiGroup":"apps","namespaced":false,"verbs":["list","delete"]}`), "")
	s.Contains(line, "apiGroup=apps namespaced=false verbs=list,delete verbosity=minimal")
}

func (s *oplogSuite) TestFormatExplainFieldPath() {
	line := formatOperation(oplogStart, time.Millisecond, ToolExplain,
		json.RawMessage(`{"verbosity":"standard","resource":"deployments","fieldPath":"spec.strategy"}`), "")
	s.Contains(line, "resource=deployments fieldPath=spec.strategy verbosity=standard")
}

func (s *oplogSuite) TestFormatFailureQuotesAndKeepsOneLine() {
	line := formatOperation(oplogStart, time.Millisecond, ToolGet, json.RawMessage(`{"verbosity":"x","resource":"pods"}`),
		"invalid namespace scope: pods is namespaced;\nsupply \"namespace\"")
	s.NotContains(line, "\n")
	s.Contains(line, "level=WARN op=get")
	s.Contains(line, `status=FAIL error="invalid namespace scope: pods is namespaced;\nsupply \"namespace\""`)
}

func (s *oplogSuite) TestFormatUndecodableArgumentsStillLogged() {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`not json`), json.RawMessage(`[1]`)} {
		line := formatOperation(oplogStart, time.Millisecond, ToolAPIVersions, raw, "")
		s.Equal("ts=2026-12-11T17:40:01.123Z level=INFO op=api_versions namespace=- duration=1ms status=OK", line)
	}
}

func (s *oplogSuite) TestQuoteIfNeeded() {
	s.Equal(`""`, quoteIfNeeded(""))
	s.Equal("plain", quoteIfNeeded("plain"))
	s.Equal(`"a b"`, quoteIfNeeded("a b"))
	s.Equal(`"a=b"`, quoteIfNeeded("a=b"))
	s.Equal(`"a\x01b"`, quoteIfNeeded("a\x01b"))
	s.Equal(`"a\x7fb"`, quoteIfNeeded("a\x7fb"), "DEL")
	s.Equal(`"a\u0085b"`, quoteIfNeeded("a\u0085b"), "NEL")
	s.Equal(`"a\u2028b"`, quoteIfNeeded("a\u2028b"), "line separator")
	s.Equal(`"a\u00a0b"`, quoteIfNeeded("a\u00a0b"), "no-break space")
	s.Equal(`"a\xffb"`, quoteIfNeeded("a\xffb"), "invalid UTF-8")
	s.Equal(`"a\"b"`, quoteIfNeeded(`a"b`))
	s.Equal("café-日本", quoteIfNeeded("café-日本"), "printable Unicode stays unquoted")
}

func (s *oplogSuite) TestFormatNeverSplitsLine() {
	nasty := "a\nb\rc\u2028d\u0085e\x7ff\xffg"
	line := formatOperation(oplogStart, time.Millisecond, ToolGet,
		json.RawMessage(`{"verbosity":"`+"x"+`","resource":"pods","labelSelector":`+strconv.Quote(nasty)+`}`), nasty)
	for _, sep := range []string{"\n", "\r", "\u2028", "\u0085", "\x7f", "\xff"} {
		s.NotContains(line, sep)
	}
	s.Equal(1, len(strings.Split(line, "\n")))
}

func (s *oplogSuite) TestOutcomeError() {
	s.Equal("boom", outcomeError(nil, errors.New("boom")))
	s.Equal("", outcomeError(&mcp.CallToolResult{}, nil))
	s.Equal("", outcomeError(nil, nil))
	s.Equal("bad input", outcomeError(&mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "bad input"}}}, nil))
	s.Equal("tool returned an error", outcomeError(&mcp.CallToolResult{IsError: true}, nil))
}

// syncBuf is a goroutine-safe buffer for concurrent log writers.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func (s *oplogSuite) loggedSession(out *syncBuf) *mcp.ClientSession {
	oplog := NewOperationLog(NewLogger(out))
	srv, err := NewServerWithLog(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)), oplog)
	s.Require().NoError(err)
	return connectClient(s.T(), srv)
}

func (s *oplogSuite) TestMiddlewareLogsSuccessAndFailure() {
	var out syncBuf
	cs := s.loggedSession(&out)

	ok, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolAPIVersions, Arguments: map[string]any{"verbosity": "standard"}})
	s.Require().NoError(err)
	s.False(ok.IsError)
	bad, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolGet, Arguments: map[string]any{"verbosity": "bogus", "resource": "pods", "namespace": "ns"}})
	s.Require().NoError(err)
	s.True(bad.IsError)

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	s.Require().Len(lines, 2)
	s.Regexp(`^ts=\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z level=INFO op=api_versions namespace=- verbosity=standard duration=\S+ status=OK$`, lines[0])
	s.Regexp(`^ts=\S+Z level=WARN op=get namespace=ns resource=pods verbosity=bogus duration=\S+ status=FAIL error="invalid verbosity: .*"$`, lines[1])
}

func (s *oplogSuite) TestMiddlewareDoesNotLogNonToolCalls() {
	var out syncBuf
	cs := s.loggedSession(&out)
	_, err := cs.ListTools(context.Background(), nil)
	s.Require().NoError(err)
	s.Empty(out.String())
}

func (s *oplogSuite) TestMiddlewareLogsSchemaValidationFailure() {
	var out syncBuf
	cs := s.loggedSession(&out)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolAPIVersions, Arguments: map[string]any{}})
	// The SDK reports missing required input either as a protocol error or as an
	// error result; the caller must see a failure and the log must record it.
	s.True(err != nil || (res != nil && res.IsError), "missing required input must fail the call")
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	s.Require().Len(lines, 1, "the rejected call is logged exactly once")
	s.Contains(lines[0], "op=api_versions namespace=-")
	s.Contains(lines[0], "status=FAIL error=")
}

func (s *oplogSuite) TestMiddlewareTimestampAndDurationUseClock() {
	var out syncBuf
	oplog := NewOperationLog(NewLogger(&out))
	calls := 0
	oplog.now = func() time.Time {
		calls++
		return oplogStart.Add(time.Duration(calls-1) * 250 * time.Millisecond)
	}
	handler := oplog.Middleware()(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{}, nil
	})
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: ToolTop, Arguments: json.RawMessage(`{"verbosity":"minimal","resource":"nodes"}`)}}
	_, err := handler(context.Background(), "tools/call", req)
	s.Require().NoError(err)
	s.Equal("ts=2026-12-11T17:40:01.123Z level=INFO op=top namespace=- resource=nodes verbosity=minimal duration=250ms status=OK\n", out.String())
}

func (s *oplogSuite) TestMiddlewareLogsHandlerError() {
	var out syncBuf
	oplog := NewOperationLog(NewLogger(&out))
	boom := errors.New("boom")
	handler := oplog.Middleware()(func(context.Context, string, mcp.Request) (mcp.Result, error) { return nil, boom })
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: ToolLogs, Arguments: json.RawMessage(`{"pod":"p","namespace":"n","verbosity":"standard"}`)}}
	_, err := handler(context.Background(), "tools/call", req)
	s.ErrorIs(err, boom)
	s.Contains(out.String(), "op=logs namespace=n resource=pod name=p verbosity=standard")
	s.Contains(out.String(), "status=FAIL error=boom")
}

func (s *oplogSuite) TestMiddlewareToolCallWithNilParamsPassesThrough() {
	var out syncBuf
	handler := NewOperationLog(NewLogger(&out)).Middleware()(func(context.Context, string, mcp.Request) (mcp.Result, error) { return nil, nil })
	_, err := handler(context.Background(), "tools/call", &mcp.CallToolRequest{})
	s.NoError(err)
	_, err = handler(context.Background(), "tools/call", &mcp.ListToolsRequest{})
	s.NoError(err)
	s.Empty(out.String())
}

// exclusiveWriter fails the test when two Write calls overlap in time, which
// is what happens if the OperationLog does not serialize its writes.
type exclusiveWriter struct {
	active  atomic.Int32
	overlap atomic.Bool
	lines   atomic.Int32
}

func (w *exclusiveWriter) Write(p []byte) (int, error) {
	if w.active.Add(1) > 1 {
		w.overlap.Store(true)
	}
	time.Sleep(2 * time.Millisecond)
	w.active.Add(-1)
	w.lines.Add(int32(bytes.Count(p, []byte("\n"))))
	return len(p), nil
}

func (s *oplogSuite) TestWritesAreSerialized() {
	w := &exclusiveWriter{}
	logger := NewLogger(w)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			logger.write("ts=x op=get status=OK")
		}()
	}
	wg.Wait()
	s.False(w.overlap.Load(), "writes to the log writer must not overlap")
	s.Equal(int32(20), w.lines.Load())
}

func (s *oplogSuite) TestConcurrentCallsProduceWholeLines() {
	var out syncBuf
	cs := s.loggedSession(&out)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolAPIVersions, Arguments: map[string]any{"verbosity": "minimal"}})
			s.NoError(err)
		}()
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	s.Len(lines, 20)
	for _, l := range lines {
		s.Regexp(`^ts=\S+ level=INFO op=api_versions namespace=- verbosity=minimal duration=\S+ status=OK$`, l)
	}
}

func (s *oplogSuite) TestNilLogDisablesLogging() {
	var out syncBuf
	_ = NewOperationLog(NewLogger(&out)) // exists but is not attached to the server
	srv, err := NewServerWithLog(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)), nil)
	s.Require().NoError(err)
	res, err := connectClient(s.T(), srv).CallTool(context.Background(), &mcp.CallToolParams{Name: ToolAPIVersions, Arguments: map[string]any{"verbosity": "minimal"}})
	s.Require().NoError(err)
	s.False(res.IsError)
	s.True(strings.HasPrefix(resultText(s.T(), res, 0), "GROUPVERSION\nv1\napps/v1\n"), "the tool works without a log")
	s.Empty(out.String())
}

func (s *oplogSuite) TestNewServerWithLogRejectsNilCluster() {
	srv, err := NewServerWithLog(nil, NewOperationLog(NewLogger(&syncBuf{})))
	s.Nil(srv)
	s.Error(err)
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func (s *oplogSuite) TestWriterFailureDoesNotFailToolCall() {
	oplog := NewOperationLog(NewLogger(failingWriter{}))
	srv, err := NewServerWithLog(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)), oplog)
	s.Require().NoError(err)
	res, err := connectClient(s.T(), srv).CallTool(context.Background(), &mcp.CallToolParams{Name: ToolAPIVersions, Arguments: map[string]any{"verbosity": "minimal"}})
	s.Require().NoError(err)
	s.False(res.IsError)
}
