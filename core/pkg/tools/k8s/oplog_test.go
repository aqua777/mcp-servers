package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

// capturedRecord is one record seen by recordingHandler.
type capturedRecord struct {
	Level slog.Level
	Msg   string
	Attrs []slog.Attr
}

// keys returns the attribute keys in order.
func (r capturedRecord) keys() []string {
	out := make([]string, len(r.Attrs))
	for i, a := range r.Attrs {
		out[i] = a.Key
	}
	return out
}

// get returns the string form of the attribute named key, and whether it exists.
func (r capturedRecord) get(key string) (string, bool) {
	for _, a := range r.Attrs {
		if a.Key == key {
			return a.Value.String(), true
		}
	}
	return "", false
}

// recordingHandler is a concurrency-safe slog.Handler that keeps every record.
type recordingHandler struct {
	mu   *sync.Mutex
	recs *[]capturedRecord
}

func newRecordingLogger() (*slog.Logger, func() []capturedRecord) {
	h := recordingHandler{mu: &sync.Mutex{}, recs: &[]capturedRecord{}}
	return slog.New(h), func() []capturedRecord {
		h.mu.Lock()
		defer h.mu.Unlock()
		return append([]capturedRecord(nil), *h.recs...)
	}
}

func (recordingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h recordingHandler) WithAttrs([]slog.Attr) slog.Handler     { return h }
func (h recordingHandler) WithGroup(string) slog.Handler          { return h }

func (h recordingHandler) Handle(_ context.Context, r slog.Record) error {
	rec := capturedRecord{Level: r.Level, Msg: r.Message}
	r.Attrs(func(a slog.Attr) bool {
		rec.Attrs = append(rec.Attrs, a)
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	*h.recs = append(*h.recs, rec)
	return nil
}

// lockedBuffer is a bytes.Buffer safe for concurrent writers.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// lines returns the non-empty lines written so far.
func (b *lockedBuffer) lines() []string {
	var out []string
	for _, l := range strings.Split(b.String(), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

type oplogTestSuite struct {
	suite.Suite
}

func TestOplogTestSuite(t *testing.T) {
	suite.Run(t, new(oplogTestSuite))
}

// serve starts a fake API and an MCP session whose server logs to logger.
func (s *oplogTestSuite) serve(logger *slog.Logger, extra map[string]stubResponse) *mcp.ClientSession {
	cs, _ := serveTools(s.T(), Options{OperationLogger: logger}, extra)
	return cs
}

// attrKeys returns the keys of attrs in order.
func attrKeys(attrs []slog.Attr) []string {
	return capturedRecord{Attrs: attrs}.keys()
}

func (s *oplogTestSuite) TestOperationAttrsAllowList() {
	cases := []struct {
		tool string
		args string
		want []string
	}{
		{ToolUseContext, `{"name":"b"}`, []string{"target_context"}},
		{ToolAPIResources, `{"api_group":"apps","namespaced":true}`, []string{"api_group", "namespaced"}},
		{ToolGetResources,
			`{"kind":"pods","name":"x","namespace":"n","all_namespaces":true,"label_selector":"a=b","field_selector":"c=d","limit":5,"output":"full"}`,
			[]string{"kind", "name", "namespace", "all_namespaces", "label_selector", "field_selector", "limit", "output"}},
		{ToolDescribe, `{"kind":"nodes","name":"x","namespace":"n","output":"full","node_pods":3}`, []string{"kind", "name", "namespace", "output", "node_pods"}},
		{ToolGetLogs, `{"pod":"p","namespace":"n","container":"c","previous":true,"tail_lines":10,"max_line_bytes":200,"grep":"secret","since":"5m"}`,
			[]string{"pod", "namespace", "container", "previous", "tail_lines", "max_line_bytes", "since"}},
		{ToolGetEvents, `{"namespace":"n","all_namespaces":true,"object_kind":"Pod","object_name":"p","warnings_only":true}`,
			[]string{"namespace", "all_namespaces", "object_kind", "object_name", "warnings_only"}},
		{ToolTop, `{"target":"pods","namespace":"n","sort_by":"memory","all_namespaces":true,"containers":true,"label_selector":"a=b","limit":5}`,
			[]string{"target", "namespace", "sort_by", "all_namespaces", "containers", "label_selector", "limit"}},
		{ToolRolloutStatus, `{"kind":"deployments","name":"x","namespace":"n"}`, []string{"kind", "name", "namespace"}},
		{ToolServiceCheck, `{"service":"web","namespace":"n"}`, []string{"service", "namespace"}},
		{ToolListContexts, `{}`, nil},
	}
	for _, c := range cases {
		extra := strings.TrimSuffix(c.args, "}") + `,"extra":"zzz","format":"json","continue":"tok"}`
		if c.args == `{}` {
			extra = `{"extra":"zzz"}`
		}
		s.Equal(append([]string{}, c.want...), attrKeys(operationAttrs(c.tool, json.RawMessage(extra))), c.tool)
	}
}

func (s *oplogTestSuite) TestOperationAttrsValuesAndTypes() {
	attrs := operationAttrs(ToolGetResources, json.RawMessage(`{"kind":"pods","limit":7,"all_namespaces":true,"label_selector":"app=web,password=x"}`))
	got := map[string]string{}
	for _, a := range attrs {
		got[a.Key] = a.Value.String()
	}
	s.Equal(map[string]string{"kind": "pods", "limit": "7", "all_namespaces": "true", "label_selector": "app=web,password=***"}, got)

	attrs = operationAttrs(ToolUseContext, json.RawMessage(`{"name":"prod"}`))
	s.Require().Len(attrs, 1)
	s.Equal("target_context", attrs[0].Key)
	s.Equal("prod", attrs[0].Value.String())
}

func (s *oplogTestSuite) TestOperationAttrsDegenerateInput() {
	for _, raw := range []string{"", "null", "{bad", `[1]`, `{}`} {
		s.Empty(operationAttrs(ToolGetResources, json.RawMessage(raw)), raw)
	}
	s.Empty(operationAttrs("unknown_tool", json.RawMessage(`{"kind":"pods"}`)))
	// Mismatched types are skipped, matching ones are kept.
	attrs := operationAttrs(ToolGetResources, json.RawMessage(`{"kind":"pods","all_namespaces":"yes","limit":"3","name":5,"label_selector":true}`))
	s.Equal([]string{"kind"}, attrKeys(attrs))
	// Zero values are omitted.
	s.Empty(operationAttrs(ToolGetLogs, json.RawMessage(`{"pod":"","previous":false,"tail_lines":0}`)))
	// A bool where a string is expected and vice versa.
	s.Empty(operationAttrs(ToolGetLogs, json.RawMessage(`{"pod":true,"previous":"true","tail_lines":true}`)))
}

func (s *oplogTestSuite) TestRedactSelector() {
	cases := map[string]string{
		"app=web":                     "app=web",
		"app=web,password=hunter2":    "app=web,password=***",
		"API_TOKEN==abc":              "API_TOKEN==***",
		"auth-mode!=x":                "auth-mode!=***",
		"secretKey in (a,b)":          "secretKey in (***)",
		"apikey notin (a)":            "apikey notin (***)",
		"env in (a,b),tier=db":        "env in (a,b),tier=db",
		"env in (a,b),token=t":        "env in (a,b),token=***",
		"!canary":                     "!canary",
		"canary":                      "canary",
		"!password":                   "!password",
		"password":                    "password",
		"":                            "",
		"=,=":                         "=,=",
		"status.phase=Running":        "status.phase=Running",
		"metadata.name=a,x in (a":     "metadata.name=a,x in (a",
		"password in (hunter2":        "password in (***)",
		"app=web,API_TOKEN notin (a,": "app=web,API_TOKEN notin (***)",
		"secret in (a,b)x":            "secret in (***)",
		"Private-Key=abc,passwd!=def": "Private-Key=***,passwd!=***",
	}
	for in, want := range cases {
		s.Equal(want, redactSelector(in), in)
	}
}

func (s *oplogTestSuite) TestSanitizeValue() {
	s.Equal("plain", sanitizeValue("plain"))
	long := strings.Repeat("a", 300)
	s.Equal(strings.Repeat("a", 256)+"...(truncated)", sanitizeValue(long))
	// A 3-byte rune straddling byte 256 must not be split.
	boundary := strings.Repeat("a", 255) + "€" + "tail"
	got := sanitizeValue(boundary)
	s.Equal(strings.Repeat("a", 255)+"...(truncated)", got)
	s.Equal("a?b?c?d", sanitizeValue("a\nb\tc\x1bd"))
}

func (s *oplogTestSuite) TestSessionTag() {
	s.Empty(sessionTag(""))
	tag := sessionTag("session-one")
	s.Regexp(`^[0-9a-f]{8}$`, tag)
	s.Equal(tag, sessionTag("session-one"))
	s.NotEqual(tag, sessionTag("session-two"))
	s.NotContains(tag, "session-one")
}

func (s *oplogTestSuite) TestMiddlewareSuccessRecord() {
	logger, records := newRecordingLogger()
	cs := s.serve(logger, map[string]stubResponse{
		"/api/v1/namespaces/payments/pods": {Body: tableDoc(s.T(), "", nil, []string{"NAME", "STATUS"}, []string{"web-1", "Running"})},
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "namespace": "payments", "label_selector": "app=web"})
	s.False(res.IsError)

	recs := records()
	s.Require().Len(recs, 1)
	r := recs[0]
	s.Equal(slog.LevelInfo, r.Level)
	s.Equal("k8s operation", r.Msg)
	s.Equal([]string{"tool", "context", "kind", "namespace", "label_selector", "outcome", "duration"}, r.keys())
	for key, want := range map[string]string{"tool": ToolGetResources, "context": "a", "kind": "pods", "namespace": "payments", "label_selector": "app=web", "outcome": "ok"} {
		got, _ := r.get(key)
		s.Equal(want, got, key)
	}
}

func (s *oplogTestSuite) TestMiddlewareToolErrors() {
	logger, records := newRecordingLogger()
	cs := s.serve(logger, map[string]stubResponse{
		logPodPath: {Status: 404, Body: statusBody(404, "NotFound", "pods \"missing-pod\" not found")},
	})
	secrets := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "secrets", "name": "db"})
	s.True(secrets.IsError)
	missing := callTool(s.T(), cs, ToolGetLogs, map[string]any{"pod": "web-1", "previous": true, "tail_lines": 100})
	s.True(missing.IsError)

	recs := records()
	s.Require().Len(recs, 2)
	wantKeys := [][]string{
		{"tool", "context", "kind", "name", "outcome", "duration"},
		{"tool", "context", "pod", "previous", "tail_lines", "outcome", "duration"},
	}
	forbidden := []string{resultText(secrets), resultText(missing), "not found", "NotFound", "missing-pod"}
	for i := range recs {
		s.Equal(slog.LevelWarn, recs[i].Level)
		outcome, _ := recs[i].get("outcome")
		s.Equal("error", outcome)
		s.Equal(wantKeys[i], recs[i].keys())
		for _, a := range recs[i].Attrs {
			for _, f := range forbidden {
				s.NotContains(a.Value.String(), f, a.Key)
			}
		}
	}
	name, _ := recs[0].get("name")
	s.Equal("db", name)
	prev, _ := recs[1].get("previous")
	s.Equal("true", prev)
}

func (s *oplogTestSuite) TestMiddlewareUseContext() {
	logger, records := newRecordingLogger()
	api := newFakeAPI(s.T())
	api.routes = diagnosticRoutes(s.T(), nil)
	path := writeKubeconfig(s.T(), testKubeconfig(api.URL, "a", "a", "b"))
	opts, err := normalizeOptions(Options{Kubeconfig: path, OperationLogger: logger})
	s.Require().NoError(err)
	cluster, err := newCluster(opts)
	s.Require().NoError(err)
	cs := connectClient(s.T(), newServerWith(cluster, newFormatter(opts), opts))

	s.False(callTool(s.T(), cs, ToolUseContext, map[string]any{"name": "b"}).IsError)
	s.False(callTool(s.T(), cs, ToolListContexts, nil).IsError)

	recs := records()
	s.Require().Len(recs, 2)
	ctxBefore, _ := recs[0].get("context")
	target, _ := recs[0].get("target_context")
	s.Equal("a", ctxBefore)
	s.Equal("b", target)
	ctxAfter, _ := recs[1].get("context")
	s.Equal("b", ctxAfter)
	s.Equal([]string{"tool", "context", "outcome", "duration"}, recs[1].keys())
}

func (s *oplogTestSuite) TestMiddlewareIgnoresNonToolMethods() {
	logger, records := newRecordingLogger()
	cs := s.serve(logger, nil)
	_, err := cs.ListTools(context.Background(), nil)
	s.Require().NoError(err)
	s.Empty(records())
}

func (s *oplogTestSuite) TestMiddlewareLeavesResultUnchanged() {
	extra := map[string]stubResponse{"/api/v1/namespaces/default/pods": {Body: tableDoc(s.T(), "", nil, []string{"NAME"}, []string{"web-1"})}}
	args := map[string]any{"kind": "pods"}
	plain, _ := serveTools(s.T(), Options{}, extra)
	logger, records := newRecordingLogger()
	logged := s.serve(logger, extra)

	for _, a := range []map[string]any{args, {"kind": "secrets"}} {
		want := callTool(s.T(), plain, ToolGetResources, a)
		got := callTool(s.T(), logged, ToolGetResources, a)
		s.Equal(resultText(want), resultText(got))
		s.Equal(want.IsError, got.IsError)
	}
	s.Len(records(), 2)
}

func (s *oplogTestSuite) TestMiddlewareNilLoggerRegistersNothing() {
	// Capture the default slog logger, stdout and stderr: with no
	// OperationLogger nothing may be written anywhere.
	logger, records := newRecordingLogger()
	prev := slog.Default()
	slog.SetDefault(logger)
	s.T().Cleanup(func() { slog.SetDefault(prev) })
	tmp, err := os.CreateTemp(s.T().TempDir(), "stdio")
	s.Require().NoError(err)
	defer tmp.Close()
	oldOut, oldErr := os.Stdout, os.Stderr
	defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()
	os.Stdout, os.Stderr = tmp, tmp
	cs, _ := serveTools(s.T(), Options{}, nil)
	res := callTool(s.T(), cs, ToolListContexts, nil)

	s.False(res.IsError)
	s.Empty(records())
	written, err := os.ReadFile(tmp.Name())
	s.Require().NoError(err)
	s.Empty(string(written))
}

// sessionIDConn is a connection that reports a fixed MCP session ID.
type sessionIDConn struct {
	mcp.Connection
	id string
}

func (c sessionIDConn) SessionID() string { return c.id }

// sessionIDTransport wraps a transport so its connection has a session ID.
type sessionIDTransport struct {
	mcp.Transport
	id string
}

func (t sessionIDTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return sessionIDConn{Connection: conn, id: t.id}, nil
}

func (s *oplogTestSuite) TestMiddlewareSessionAttrFirst() {
	logger, records := newRecordingLogger()
	api := newFakeAPI(s.T())
	api.routes = diagnosticRoutes(s.T(), nil)
	path := writeKubeconfig(s.T(), testKubeconfig(api.URL, "a", "a"))
	opts, err := normalizeOptions(Options{Kubeconfig: path, OperationLogger: logger})
	s.Require().NoError(err)
	cluster, err := newCluster(opts)
	s.Require().NoError(err)
	server := newServerWith(cluster, newFormatter(opts), opts)

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, sessionIDTransport{Transport: st, id: "session-one"}, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = cs.Close() })

	s.False(callTool(s.T(), cs, ToolListContexts, nil).IsError)
	recs := records()
	s.Require().Len(recs, 1)
	s.Equal([]string{"session", "tool", "context", "outcome", "duration"}, recs[0].keys())
	tag, _ := recs[0].get("session")
	s.Equal(sessionTag("session-one"), tag)
	s.NotContains(tag, "session-one")
}

func (s *oplogTestSuite) TestMiddlewareLineInjection() {
	var out lockedBuffer
	cs := s.serve(slog.New(slog.NewTextHandler(&out, nil)), nil)
	callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "pods", "name": "x\nlevel=ERROR msg=forged"})

	lines := out.lines()
	s.Require().Len(lines, 1, out.String())
	s.Contains(lines[0], `msg="k8s operation"`)
	s.Equal(1, strings.Count(out.String(), "\n"), out.String())
	s.True(strings.HasSuffix(out.String(), "\n"))
	s.Equal(1, strings.Count(out.String(), "level=ERROR msg=forged"), out.String())
	s.Contains(lines[0], `name="x?level=ERROR msg=forged"`)
}

func (s *oplogTestSuite) TestMiddlewareConcurrentSessions() {
	var out lockedBuffer
	logger := slog.New(slog.NewTextHandler(&out, nil))
	api := newFakeAPI(s.T())
	api.routes = diagnosticRoutes(s.T(), nil)
	path := writeKubeconfig(s.T(), testKubeconfig(api.URL, "a", "a"))
	opts, err := normalizeOptions(Options{Kubeconfig: path, OperationLogger: logger})
	s.Require().NoError(err)
	cluster, err := newCluster(opts)
	s.Require().NoError(err)
	server := newServerWith(cluster, newFormatter(opts), opts)
	sessions := []*mcp.ClientSession{connectClient(s.T(), server), connectClient(s.T(), server)}

	const perSession = 10
	var wg sync.WaitGroup
	for _, cs := range sessions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range perSession {
				_, _ = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolListContexts})
			}
		}()
	}
	wg.Wait()

	lines := out.lines()
	s.Len(lines, 2*perSession)
	for _, l := range lines {
		s.True(strings.HasPrefix(l, "time="), l)
		s.Contains(l, "tool=k8s_list_contexts")
		s.Contains(l, "outcome=ok")
		s.Equal(1, strings.Count(l, "duration="), l)
	}
}

func (s *oplogTestSuite) TestMiddlewareDoesNotLeakSensitiveValues() {
	var out lockedBuffer
	api := newFakeAPI(s.T())
	api.routes = diagnosticRoutes(s.T(), map[string]stubResponse{
		"/api/v1/namespaces/default/pods": {Body: tableDoc(s.T(), "NEXTTOKEN", nil, []string{"NAME"}, []string{"RESULTBODYMARK"})},
	})
	cfg := testKubeconfig(api.URL, "a", "a")
	cfg.AuthInfos["LEAKUSERMARK"] = cfg.AuthInfos["user-a"]
	cfg.Contexts["a"].AuthInfo = "LEAKUSERMARK"
	path := writeKubeconfig(s.T(), cfg)
	opts, err := normalizeOptions(Options{Kubeconfig: path, OperationLogger: slog.New(slog.NewTextHandler(&out, nil))})
	s.Require().NoError(err)
	cluster, err := newCluster(opts)
	s.Require().NoError(err)
	cs := connectClient(s.T(), newServerWith(cluster, newFormatter(opts), opts))

	res := callTool(s.T(), cs, ToolGetResources, map[string]any{
		"kind": "pods", "continue": "SECRETCONT", "label_selector": "app=web,token=SECRETSEL", "format": "json",
	})
	s.False(res.IsError, resultText(res))
	s.Contains(resultText(res), "RESULTBODYMARK")

	logged := out.String()
	s.NotEmpty(logged)
	host := strings.TrimPrefix(api.URL, "http://")
	for _, secret := range []string{"SECRETCONT", "SECRETSEL", host, "LEAKUSERMARK", "RESULTBODYMARK", "NEXTTOKEN", "tok-a"} {
		s.NotContains(logged, secret)
	}
	s.Contains(logged, `label_selector="app=web,token=***"`)
}

func (s *oplogTestSuite) TestCallFailed() {
	s.True(callFailed(nil, context.Canceled))
	s.True(callFailed(&mcp.CallToolResult{IsError: true}, nil))
	s.False(callFailed(&mcp.CallToolResult{}, nil))
	s.False(callFailed(nil, nil))
	s.False(callFailed((*mcp.CallToolResult)(nil), nil))
}

func (s *oplogTestSuite) TestRequestHelpersTolerateOtherRequests() {
	req := &mcp.ListToolsRequest{}
	tool, raw := requestToolCall(req)
	s.Empty(tool)
	s.Nil(raw)
	s.Empty(requestSessionID(req))
}
