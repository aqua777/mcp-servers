package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

// Coverage exception (documented per CLAUDE.md): runK8sMCPExample, connectStdio
// and main are not unit-tested. connectStdio spawns `go run ../../cmd/k8s-mcp` as a
// subprocess and talks stdio to it against a live kubeconfig/cluster, and main
// calls krait's Execute and log.Fatal, which parse os.Args and exit the
// process. The HTTP path (httpSettings, newHTTPTransport, connectHTTP),
// resolveKubeconfig and printTool are tested directly; useSession is only
// partly tested (its ListTools error and success-path printTool branches need a
// live k8s server and are covered by the demos, not by unit tests).

type ExampleTestSuite struct {
	suite.Suite
}

func TestExampleTestSuite(t *testing.T) {
	suite.Run(t, new(ExampleTestSuite))
}

func (s *ExampleTestSuite) TestMissingKubeconfigGivesClearError() {
	_, err := resolveKubeconfig(filepath.Join(s.T().TempDir(), "absent"))
	s.Require().Error(err)
	s.Contains(err.Error(), "kubeconfig not found")
	s.Contains(err.Error(), "--kubeconfig")
}

func (s *ExampleTestSuite) TestExistingKubeconfigIsReturned() {
	path := filepath.Join(s.T().TempDir(), "config")
	s.Require().NoError(os.WriteFile(path, []byte("x"), 0o600))
	got, err := resolveKubeconfig(path)
	s.Require().NoError(err)
	s.Equal(path, got)
}

func (s *ExampleTestSuite) TestEnvFallback() {
	path := filepath.Join(s.T().TempDir(), "config")
	s.Require().NoError(os.WriteFile(path, []byte("x"), 0o600))
	s.T().Setenv("KUBECONFIG", path+string(os.PathListSeparator)+"/other")
	got, err := resolveKubeconfig("")
	s.Require().NoError(err)
	s.Equal(path, got)
}

func (s *ExampleTestSuite) TestHomeFallback() {
	home := s.T().TempDir()
	s.T().Setenv("HOME", home)
	s.T().Setenv("KUBECONFIG", "")
	_, err := resolveKubeconfig("")
	s.Require().Error(err)
	s.Contains(err.Error(), filepath.Join(home, ".kube", "config"))

	s.Require().NoError(os.MkdirAll(filepath.Join(home, ".kube"), 0o700))
	s.Require().NoError(os.WriteFile(filepath.Join(home, ".kube", "config"), []byte("x"), 0o600))
	got, err := resolveKubeconfig("")
	s.Require().NoError(err)
	s.Equal(filepath.Join(home, ".kube", "config"), got)
}

func (s *ExampleTestSuite) session() *mcp.ClientSession {
	ctx := context.Background()
	server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "ok", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hello"}}}, nil
		})
	server.AddTool(&mcp.Tool{Name: "bad", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "boom"}}}, nil
		})
	ct, st := mcp.NewInMemoryTransports()
	_, err := server.Connect(ctx, st, nil)
	s.Require().NoError(err)
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, ct, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = sess.Close() })
	return sess
}

func (s *ExampleTestSuite) TestPrintTool() {
	sess := s.session()
	s.NoError(printTool(context.Background(), sess, "ok", map[string]any{}))
	err := printTool(context.Background(), sess, "bad", map[string]any{})
	s.Require().Error(err)
	s.Contains(err.Error(), "tool error")
	s.Error(printTool(context.Background(), sess, "missing", map[string]any{}))
}

// recordingServer serves a one-tool MCP server over Streamable HTTP and records
// the Authorization header of every request.
func (s *ExampleTestSuite) recordingServer() (*httptest.Server, func() []string) {
	server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "ok", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hello"}}}, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	var mu sync.Mutex
	var seen []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	s.T().Cleanup(ts.Close)
	return ts, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func (s *ExampleTestSuite) TestHTTPConnectSendsBearerToken() {
	ts, headers := s.recordingServer()
	sess, err := connectHTTP(context.Background(), ts.URL, "s3cret")
	s.Require().NoError(err)
	s.NoError(printTool(context.Background(), sess, "ok", map[string]any{}))
	s.Require().NoError(sess.Close())

	got := headers()
	s.Require().NotEmpty(got)
	for _, h := range got {
		s.Equal("Bearer s3cret", h)
	}
}

func (s *ExampleTestSuite) TestHTTPConnectWithoutTokenSendsNoHeader() {
	ts, headers := s.recordingServer()
	sess, err := connectHTTP(context.Background(), ts.URL, "")
	s.Require().NoError(err)
	s.Require().NoError(sess.Close())
	for _, h := range headers() {
		s.Empty(h)
	}
}

func (s *ExampleTestSuite) TestNewHTTPTransportEndpoint() {
	tr := newHTTPTransport("http://127.0.0.1:1/mcp", "t")
	s.Equal("http://127.0.0.1:1/mcp", tr.Endpoint)
	s.IsType(bearerRoundTripper{}, tr.HTTPClient.Transport)
	s.IsType(&http.Transport{}, newHTTPTransport("http://x/mcp", "").HTTPClient.Transport)
}

func (s *ExampleTestSuite) TestUnreachableURLNamesURL() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	url := "http://" + ln.Addr().String() + "/mcp"
	s.Require().NoError(ln.Close())

	var sess *mcp.ClientSession
	s.NotPanics(func() { sess, err = connectHTTP(context.Background(), url, "t") })
	s.Require().Error(err)
	s.Nil(sess)
	s.Contains(err.Error(), url)
	s.Contains(err.Error(), "cannot connect to k8s-mcp")
}

func (s *ExampleTestSuite) TestRejectedTokenNamesURL() {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer ts.Close()
	_, err := connectHTTP(context.Background(), ts.URL, "wrong")
	s.Require().Error(err)
	s.Contains(err.Error(), ts.URL)
}

func (s *ExampleTestSuite) TestHTTPSettings() {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	var warn bytes.Buffer
	url, token := httpSettings(env(map[string]string{"K8S_MCP_URL": "http://h/mcp", "K8S_MCP_TOKEN": "t"}), &warn)
	s.Equal("http://h/mcp", url)
	s.Equal("t", token)
	s.Empty(warn.String())

	url, token = httpSettings(env(map[string]string{}), &warn)
	s.Empty(url)
	s.Empty(token)
	s.Empty(warn.String(), "stdio path is silent")

	url, token = httpSettings(env(map[string]string{"K8S_MCP_TOKEN": "t"}), &warn)
	s.Empty(url)
	s.Empty(token)
	s.Contains(warn.String(), "K8S_MCP_TOKEN is set without K8S_MCP_URL")
	s.Contains(warn.String(), "stdio")
}

func (s *ExampleTestSuite) TestUseSessionListsToolsAndFailsOnMissingTool() {
	// The in-memory server has no k8s tools, so the first tool call fails with
	// the tool name in the error rather than panicking.
	err := useSession(context.Background(), s.session(), "default")
	s.Require().Error(err)
	s.Contains(err.Error(), "k8s_list_contexts")
}
