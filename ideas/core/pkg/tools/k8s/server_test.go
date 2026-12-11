package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/aqua777/mcp-servers/common"
	"github.com/aqua777/mcp-servers/core/pkg/runtime"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type serverTestSuite struct {
	suite.Suite
	api  *fakeAPI
	path string
}

func TestServerTestSuite(t *testing.T) {
	suite.Run(t, new(serverTestSuite))
}

func (s *serverTestSuite) SetupTest() {
	s.api = newFakeAPI(s.T())
	s.path = writeKubeconfig(s.T(), testKubeconfig(s.api.URL, "a", "a", "b", "c"))
	s.T().Setenv("KUBECONFIG", s.path)
}

// connect starts server over an in-memory transport and returns a client session.
func (s *serverTestSuite) connect(server *mcp.Server) *mcp.ClientSession {
	return connectClient(s.T(), server)
}

func (s *serverTestSuite) call(cs *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	return callTool(s.T(), cs, tool, args)
}

func (s *serverTestSuite) newServer(opts any) *mcp.Server {
	srv, err := NewServer(context.Background(), opts)
	s.Require().NoError(err)
	return srv
}

func (s *serverTestSuite) TestNewServerAcceptsNilAndZeroOptions() {
	s.NotNil(s.newServer(nil))
	s.NotNil(s.newServer(Options{}))
}

func (s *serverTestSuite) TestNewServerRejectsBadOptions() {
	for _, bad := range []any{&Options{}, "x", 42, Options{OutputFormat: "yaml"}} {
		_, err := NewServer(context.Background(), bad)
		s.Error(err, "%T", bad)
	}
}

func (s *serverTestSuite) TestNewServerFailsWithoutKubeconfig() {
	_, err := NewServer(context.Background(), Options{Kubeconfig: s.path + ".missing"})
	s.Error(err)
}

func (s *serverTestSuite) TestToolsAndAnnotations() {
	cs := s.connect(s.newServer(nil))
	list, err := cs.ListTools(context.Background(), nil)
	s.Require().NoError(err)
	byName := map[string]*mcp.Tool{}
	for _, tl := range list.Tools {
		byName[tl.Name] = tl
	}
	s.Require().Contains(byName, ToolListContexts)
	s.Require().Contains(byName, ToolUseContext)
	s.Require().Contains(byName, ToolAPIResources)
	s.Require().Contains(byName, ToolGetResources)
	for _, name := range []string{ToolDescribe, ToolGetLogs, ToolGetEvents, ToolTop, ToolRolloutStatus, ToolServiceCheck} {
		s.Require().Contains(byName, name)
	}
	s.Len(byName, 10)
	svcCheck, err := json.Marshal(byName[ToolServiceCheck].InputSchema)
	s.Require().NoError(err)
	s.Contains(string(svcCheck), `"required":["service"]`)
	top, err := json.Marshal(byName[ToolTop].InputSchema)
	s.Require().NoError(err)
	for _, want := range []string{`"sort_by"`, `"cpu","memory","pressure","name"`, `"limit"`, `"minimum":-1`, `"containers"`} {
		s.Contains(string(top), want)
	}
	s.Contains(byName[ToolTop].Description, "25")
	describe, err := json.Marshal(byName[ToolDescribe].InputSchema)
	s.Require().NoError(err)
	for _, want := range []string{`"node_pods":{"description"`, `"minimum":-1`, `"type":"integer"`, "default 15", "-1 lists all"} {
		s.Contains(string(describe), want)
	}
	var describeSchema, topSchema struct {
		Properties map[string]struct {
			Type    string   `json:"type"`
			Minimum *float64 `json:"minimum"`
			Enum    []string `json:"enum"`
		} `json:"properties"`
	}
	s.Require().NoError(json.Unmarshal(describe, &describeSchema))
	nodePods := describeSchema.Properties["node_pods"]
	s.Equal("integer", nodePods.Type)
	s.Require().NotNil(nodePods.Minimum)
	s.Equal(float64(-1), *nodePods.Minimum)
	s.Require().NoError(json.Unmarshal(top, &topSchema))
	s.Contains(topSchema.Properties["sort_by"].Enum, "pressure")
	s.Contains(byName[ToolDescribe].Description, "node_pods")
	s.Contains(string(top), "nodes only")
	logs := byName[ToolGetLogs]
	s.Contains(logs.Description, "max_line_bytes")
	schema, err := json.Marshal(logs.InputSchema)
	s.Require().NoError(err)
	s.Contains(string(schema), "max_line_bytes")
	for name, tl := range byName {
		s.Require().NotNil(tl.Annotations, name)
		if name == ToolUseContext {
			s.False(tl.Annotations.ReadOnlyHint)
			s.Require().NotNil(tl.Annotations.DestructiveHint)
			s.False(*tl.Annotations.DestructiveHint)
			continue
		}
		s.True(tl.Annotations.ReadOnlyHint, name)
	}
}

func (s *serverTestSuite) TestRegisteredWithRuntime() {
	s.Panics(func() { runtime.Register(common.MCP_K8s, NewServer) }, "duplicate registration proves init() registered it")
}

func (s *serverTestSuite) TestListContextsText() {
	cs := s.connect(s.newServer(Options{AllowedContexts: []string{"a", "b"}}))
	res := s.call(cs, ToolListContexts, nil)
	s.False(res.IsError)
	txt := res.Content[0].(*mcp.TextContent).Text
	s.Contains(txt, "context: a  cluster: cl-a")
	s.Contains(txt, "* a ")
	s.Contains(txt, "allowed=false")
}

func (s *serverTestSuite) TestListContextsJSON() {
	cs := s.connect(s.newServer(Options{OutputFormat: "json"}))
	res := s.call(cs, ToolListContexts, nil)
	var got struct {
		Context string        `json:"context"`
		Cluster string        `json:"cluster"`
		Data    []ContextInfo `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &got))
	s.Equal("a", got.Context)
	s.Equal("cl-a", got.Cluster)
	s.Len(got.Data, 3)
}

func (s *serverTestSuite) TestUseContextSuccessAndErrors() {
	before := readFile(s.T(), s.path)
	cs := s.connect(s.newServer(Options{AllowedContexts: []string{"a", "b"}}))

	res := s.call(cs, ToolUseContext, map[string]any{"name": "b"})
	s.False(res.IsError)
	txt := res.Content[0].(*mcp.TextContent).Text
	s.Contains(txt, "context: b  cluster: cl-b")

	res = s.call(cs, ToolUseContext, map[string]any{"name": "zzz"})
	s.True(res.IsError)
	s.Contains(res.Content[0].(*mcp.TextContent).Text, "available contexts")

	res = s.call(cs, ToolUseContext, map[string]any{"name": "c"})
	s.True(res.IsError)
	s.Contains(res.Content[0].(*mcp.TextContent).Text, "allowed contexts")

	s.Equal(before, readFile(s.T(), s.path))
}

func (s *serverTestSuite) TestUseContextEmptyNameRejected() {
	cs := s.connect(s.newServer(nil))
	res := s.call(cs, ToolUseContext, map[string]any{"name": ""})
	s.True(res.IsError)
	s.Contains(res.Content[0].(*mcp.TextContent).Text, `"name"`)
}

func (s *serverTestSuite) TestDecodeArgs() {
	var args struct{ Name string }
	s.NoError(decodeArgs(nil, &args))
	s.Error(decodeArgs([]byte("{"), &args))
	s.NoError(decodeArgs([]byte(`{"Name":"x"}`), &args))
	s.Equal("x", args.Name)
}

// stubCluster is a Cluster whose behaviour is fixed per test.
type stubCluster struct {
	ctxErr error
}

func (c *stubCluster) Current() ContextInfo { return ContextInfo{Name: "stub", Cluster: "stub-cl"} }
func (c *stubCluster) Contexts() ([]ContextInfo, error) {
	return nil, c.ctxErr
}
func (c *stubCluster) UseContext(context.Context, string) (ContextInfo, error) {
	return ContextInfo{}, c.ctxErr
}

func (c *stubCluster) APIResources(context.Context, APIResourceFilter) ([]APIResource, error) {
	return nil, c.ctxErr
}
func (c *stubCluster) ResolveKind(context.Context, string) (APIResource, error) {
	return APIResource{}, c.ctxErr
}
func (c *stubCluster) Table(context.Context, GetRequest) (*Table, error) { return nil, c.ctxErr }
func (c *stubCluster) Object(context.Context, GetRequest) (*unstructured.Unstructured, error) {
	return nil, c.ctxErr
}
func (c *stubCluster) ObjectList(context.Context, GetRequest) (*unstructured.UnstructuredList, error) {
	return nil, c.ctxErr
}

func (c *stubCluster) Events(context.Context, EventFilter) ([]corev1.Event, error) {
	return nil, c.ctxErr
}
func (c *stubCluster) Logs(context.Context, LogRequest) (LogResult, error) {
	return LogResult{}, c.ctxErr
}
func (c *stubCluster) Metrics(context.Context, MetricsRequest) (*MetricsResult, error) {
	return nil, c.ctxErr
}

// diagnosticArgs are valid arguments for each diagnostic tool.
var diagnosticArgs = map[string]map[string]any{
	ToolDescribe:      {"kind": "pods", "name": "p"},
	ToolGetLogs:       {"pod": "p"},
	ToolGetEvents:     {"object_kind": "pods", "object_name": "p"},
	ToolTop:           {"target": "nodes"},
	ToolRolloutStatus: {"kind": "deploy", "name": "d"},
	ToolServiceCheck:  {"service": "web"},
}

func (s *serverTestSuite) TestHandlersReportClusterErrors() {
	srv := newServerWith(&stubCluster{ctxErr: errors.New("kubeconfig unreadable")}, newTestFormatter(Options{}), Options{})
	cs := s.connect(srv)

	res := s.call(cs, ToolListContexts, nil)
	s.True(res.IsError)
	s.Contains(res.Content[0].(*mcp.TextContent).Text, "kubeconfig unreadable")

	res = s.call(cs, ToolUseContext, map[string]any{"name": "x"})
	s.True(res.IsError)
	s.Contains(res.Content[0].(*mcp.TextContent).Text, "kubeconfig unreadable")

	res = s.call(cs, ToolAPIResources, nil)
	s.True(res.IsError)
	s.Contains(resultText(res), "kubeconfig unreadable")

	res = s.call(cs, ToolGetResources, map[string]any{"kind": "pods"})
	s.True(res.IsError)
	s.Contains(resultText(res), "kubeconfig unreadable")

	for tool, args := range diagnosticArgs {
		res = s.call(cs, tool, args)
		s.True(res.IsError, tool)
		s.Contains(resultText(res), "kubeconfig unreadable", tool)
	}
	res = s.call(cs, ToolGetEvents, nil)
	s.True(res.IsError)
	s.Contains(resultText(res), "kubeconfig unreadable")
}

func (s *serverTestSuite) TestDiagnosticHandlersRejectMalformedArguments() {
	ks := &k8sServer{cluster: &stubCluster{}, fmt: newTestFormatter(Options{})}
	handlers := map[string]mcp.ToolHandler{
		ToolDescribe: ks.handleDescribe, ToolGetLogs: ks.handleGetLogs, ToolGetEvents: ks.handleGetEvents,
		ToolTop: ks.handleTop, ToolRolloutStatus: ks.handleRolloutStatus, ToolServiceCheck: ks.handleServiceCheck,
	}
	for tool, handler := range handlers {
		res, err := handler(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: []byte("{")}})
		s.Require().NoError(err, tool)
		s.True(res.IsError, tool)
		s.Contains(resultText(res), "invalid arguments", tool)
		args := map[string]any{"format": "yaml"}
		maps.Copy(args, diagnosticArgs[tool])
		raw, err := json.Marshal(args)
		s.Require().NoError(err)
		res, err = handler(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: raw}})
		s.Require().NoError(err, tool)
		s.True(res.IsError, tool)
		s.Contains(resultText(res), "invalid format", tool)
	}
}

func (s *serverTestSuite) TestUseContextInvalidArguments() {
	res, err := (&k8sServer{cluster: &stubCluster{}, fmt: newTestFormatter(Options{})}).
		handleUseContext(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: []byte("{")}})
	s.Require().NoError(err)
	s.True(res.IsError)
}

func (s *serverTestSuite) TestArgumentErrorsAreInvalidArgument() {
	ks := func(opts Options) *k8sServer {
		return &k8sServer{cluster: &stubCluster{}, fmt: newTestFormatter(opts)}
	}
	handlers := []struct {
		tool    string
		handler func(*k8sServer) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error)
		invalid string
	}{
		{ToolGetResources, func(k *k8sServer) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return k.handleGetResources
		}, `{}`},
		{ToolDescribe, func(k *k8sServer) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return k.handleDescribe
		}, `{"kind":"pods"}`},
		{ToolGetEvents, func(k *k8sServer) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return k.handleGetEvents
		}, `{"object_kind":"pods"}`},
		{ToolGetLogs, func(k *k8sServer) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return k.handleGetLogs
		}, `{"pod":"a","workload":"deployment/b"}`},
		{ToolTop, func(k *k8sServer) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return k.handleTop
		}, `{"target":"services"}`},
		{ToolRolloutStatus, func(k *k8sServer) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return k.handleRolloutStatus
		}, `{"kind":"deployment"}`},
		{ToolServiceCheck, func(k *k8sServer) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return k.handleServiceCheck
		}, `{}`},
		{ToolUseContext, func(k *k8sServer) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return k.handleUseContext
		}, `{}`},
		{ToolAPIResources, func(k *k8sServer) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return k.handleAPIResources
		}, `{"format":"yaml"}`},
	}
	for _, h := range handlers {
		for _, args := range []string{h.invalid, "{"} {
			call := func(opts Options) string {
				res, err := h.handler(ks(opts))(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: []byte(args)}})
				s.Require().NoError(err, h.tool)
				s.True(res.IsError, h.tool)
				return resultText(res)
			}
			s.True(strings.HasPrefix(call(Options{}), "error: InvalidArgument: "), h.tool+" "+args)
			s.Contains(call(Options{OutputFormat: formatJSON}), `"reason": "InvalidArgument"`, h.tool+" "+args)
		}
	}
}

func (s *serverTestSuite) TestNonArgumentErrorsKeepTheirReasons() {
	f := newTestFormatter(Options{OutputFormat: formatJSON})
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: namespace %q is not allowed", ErrScope, "b"), `"reason": "Error"`},
		{ErrSecretsRefused, `"reason": "Error"`},
		{&APIError{Reason: "NotFound", Message: "gone"}, `"reason": "NotFound"`},
	} {
		s.Contains(resultText(f.fail(ContextInfo{Name: "a"}, tc.err)), tc.want, tc.err)
	}
}
