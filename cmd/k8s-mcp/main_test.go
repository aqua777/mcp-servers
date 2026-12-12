package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aqua777/krait"
	"github.com/aqua777/mcp-servers/core/pkg/tools/k8s"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type mainSuite struct{ suite.Suite }

func TestMainSuite(t *testing.T) { suite.Run(t, new(mainSuite)) }

func (s *mainSuite) SetupTest()    { krait.Reset() }
func (s *mainSuite) TearDownTest() { krait.Reset() }

// newAPIServer starts an httptest API server serving /api and /apis discovery.
func newAPIServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}})
	})
	mux.HandleFunc("/apis", func(w http.ResponseWriter, _ *http.Request) {
		v := func(gv, version string) metav1.GroupVersionForDiscovery {
			return metav1.GroupVersionForDiscovery{GroupVersion: gv, Version: version}
		}
		writeJSON(t, w, metav1.APIGroupList{
			TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"},
			Groups: []metav1.APIGroup{
				{Name: "metrics.k8s.io", Versions: []metav1.GroupVersionForDiscovery{v("metrics.k8s.io/v1beta1", "v1beta1")}, PreferredVersion: v("metrics.k8s.io/v1beta1", "v1beta1")},
				{Name: "apps", Versions: []metav1.GroupVersionForDiscovery{v("apps/v1", "v1")}, PreferredVersion: v("apps/v1", "v1")},
			},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	assert.NoError(t, json.NewEncoder(w).Encode(v))
}

// writeKubeconfig writes the demo kubeconfig pointing at server.
func writeKubeconfig(t *testing.T, server string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	content := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: dev
clusters:
- name: c1
  cluster: {server: %q}
users:
- name: u1
  user: {token: t}
contexts:
- name: dev
  context: {cluster: c1, user: u1}
- name: prod
  context: {cluster: c1, user: u1}
`, server)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// syncBuffer is a bytes.Buffer safe for the concurrent use of a logging
// goroutine and a polling test.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLog redirects the server logger and returns the buffer.
func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	logger.SetOutput(buf)
	t.Cleanup(func() { logger.SetOutput(os.Stdout) })
	return buf
}

// execute runs the app with the given arguments and returns the config the
// run function observed.
func (s *mainSuite) execute(args ...string) appConfig {
	orig := os.Args
	os.Args = append([]string{"k8s-mcp"}, args...)
	s.T().Cleanup(func() { os.Args = orig })

	var cfg appConfig
	s.Require().NoError(newApp(func([]string) error {
		cfg = loadConfig()
		return nil
	}).Execute())
	return cfg
}

func (s *mainSuite) TestFlagDefaults() {
	cfg := s.execute()
	s.Equal(appConfig{Kubeconfig: "", Context: "", Listen: "127.0.0.1:8080", LogOperations: true}, cfg)
}

func (s *mainSuite) TestFlagsReachConfig() {
	cfg := s.execute("--kubeconfig", "/k", "--context", "prod", "--listen", "127.0.0.1:9")
	s.Equal(appConfig{Kubeconfig: "/k", Context: "prod", Listen: "127.0.0.1:9", LogOperations: true}, cfg)
}

func (s *mainSuite) TestEnvReachesConfig() {
	s.T().Setenv("K8S_MCP_CONTEXT", "prod")
	s.T().Setenv("K8S_MCP_KUBECONFIG", "/env/kubeconfig")
	s.T().Setenv("K8S_MCP_LISTEN", "127.0.0.1:1234")
	cfg := s.execute()
	s.Equal(appConfig{Kubeconfig: "/env/kubeconfig", Context: "prod", Listen: "127.0.0.1:1234", LogOperations: true}, cfg)
}

func (s *mainSuite) TestRunServerRejectsPositionalArgs() {
	err := runServer(context.Background(), []string{"extra"}, appConfig{})
	s.Require().Error(err)
	s.Contains(err.Error(), "positional")
}

func (s *mainSuite) TestRunServerClusterErrors() {
	err := runServer(context.Background(), nil, appConfig{Kubeconfig: filepath.Join(s.T().TempDir(), "absent"), Listen: "127.0.0.1:0"})
	s.ErrorIs(err, k8s.ErrKubeconfig)

	path := writeKubeconfig(s.T(), "http://127.0.0.1:1")
	err = runServer(context.Background(), nil, appConfig{Kubeconfig: path, Context: "nope", Listen: "127.0.0.1:0"})
	s.ErrorIs(err, k8s.ErrContextNotFound)
}

func (s *mainSuite) TestRunServerInvalidListen() {
	path := writeKubeconfig(s.T(), "http://127.0.0.1:1")
	err := runServer(context.Background(), nil, appConfig{Kubeconfig: path, Listen: "8080"})
	s.ErrorContains(err, "invalid listen address")
}

func (s *mainSuite) TestRunServerServesUntilCancelled() {
	logs := captureLog(s.T())
	path := writeKubeconfig(s.T(), newAPIServer(s.T()).URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- runServer(ctx, nil, appConfig{Kubeconfig: path, Context: "prod", Listen: "127.0.0.1:0"})
	}()
	s.Eventually(func() bool { return strings.Contains(logs.String(), "serving MCP") }, 5*time.Second, 10*time.Millisecond)
	s.NotContains(logs.String(), "unauthenticated")

	cancel()
	select {
	case err := <-done:
		s.NoError(err)
	case <-time.After(10 * time.Second):
		s.Fail("runServer did not return after cancel")
	}
}

func (s *mainSuite) TestStartupLineUsesServerLogFormat() {
	logs := captureLog(s.T())
	path := writeKubeconfig(s.T(), newAPIServer(s.T()).URL)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runServer(ctx, nil, appConfig{Kubeconfig: path, Listen: "127.0.0.1:0"}) }()
	s.Require().Eventually(func() bool { return strings.Contains(logs.String(), "serving MCP") }, 5*time.Second, 10*time.Millisecond)
	cancel()
	s.NoError(<-done)
	s.Regexp(`(?m)^ts=\S+Z level=INFO event="serving MCP Streamable HTTP on http://127\.0\.0\.1:\d+/mcp"$`, logs.String())
	s.Regexp(`(?m)^ts=\S+Z level=INFO event="shutting down: stopping the MCP server"$`, logs.String())
	s.Regexp(`(?m)^ts=\S+Z level=INFO event="server stopped"$`, logs.String())
}

func (s *mainSuite) TestWarnIfExposed() {
	logs := captureLog(s.T())

	warnIfExposed(&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1})
	warnIfExposed(&net.TCPAddr{IP: net.ParseIP("::1"), Port: 1})
	s.Empty(logs.String())

	warnIfExposed(&net.TCPAddr{IP: net.ParseIP("0.0.0.0"), Port: 1})
	s.Equal(1, strings.Count(logs.String(), "unauthenticated"))
	s.Contains(logs.String(), " level=WARN event=")

	warnIfExposed(&net.UnixAddr{Name: "sock", Net: "unix"})
	s.Equal(2, strings.Count(logs.String(), "unauthenticated"))
}

// TestRunK8sServerRejectsArgs covers the signal-wired entrypoint on its
// failure path. The successful path is exercised through runServer; main()
// itself only maps Execute errors to exit code 1 and is not unit-testable
// without a subprocess (documented coverage exception).
func (s *mainSuite) TestRunK8sServerRejectsArgs() {
	s.Error(runK8sServer([]string{"extra"}))
}

type demoPhase1Suite struct{ suite.Suite }

func TestDemoPhase1(t *testing.T) { suite.Run(t, new(demoPhase1Suite)) }

// TestServeAPIVersionsOverHTTP starts the full server stack on 127.0.0.1:0
// and calls api_versions through a Streamable HTTP MCP client.
func (s *demoPhase1Suite) TestServeAPIVersionsOverHTTP() {
	api := newAPIServer(s.T())
	path := writeKubeconfig(s.T(), api.URL)

	ctx, cancel := context.WithCancel(context.Background())
	logs := captureLog(s.T())
	done := make(chan error, 1)
	go func() {
		done <- runServer(ctx, nil, appConfig{Kubeconfig: path, Listen: "127.0.0.1:0"})
	}()
	s.Require().Eventually(func() bool { return strings.Contains(logs.String(), "serving MCP") }, 5*time.Second, 10*time.Millisecond)
	endpoint := endpointFromLog(logs.String())

	callCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "demo", Version: "0"}, nil).
		Connect(callCtx, &mcp.StreamableClientTransport{Endpoint: endpoint}, nil)
	s.Require().NoError(err)

	tools, err := cs.ListTools(callCtx, nil)
	s.Require().NoError(err)
	names := make([]string, 0, len(tools.Tools))
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	fmt.Printf("tools: %v\n", names)
	s.ElementsMatch([]string{k8s.ToolGet, k8s.ToolDescribe, k8s.ToolExplain, k8s.ToolAPIResource, k8s.ToolAPIVersions, k8s.ToolLogs, k8s.ToolTop}, names)

	res, err := cs.CallTool(callCtx, &mcp.CallToolParams{
		Name:      k8s.ToolAPIVersions,
		Arguments: map[string]any{"verbosity": "standard"},
	})
	s.Require().NoError(err)
	out := res.Content[0].(*mcp.TextContent).Text
	fmt.Print(out)
	s.Equal("GROUPVERSION\tPREFERRED\nv1\ttrue\napps/v1\ttrue\nmetrics.k8s.io/v1beta1\ttrue\n", out)

	s.Require().NoError(cs.Close())
	cancel()
	s.NoError(<-done)
}

// endpointFromLog extracts the "http://host:port/mcp" URL from the startup log.
func endpointFromLog(logs string) string {
	i := strings.Index(logs, "http://")
	rest := logs[i:]
	return rest[:strings.IndexAny(rest, "\" \n")]
}

// TestOperationsLoggedWithTheServerLog starts the full stack with operation
// logging enabled and checks that a successful and a failing tool call each
// produce one operation line, in the same stream and format as the startup
// message.
func (s *mainSuite) TestOperationsLoggedWithTheServerLog() {
	path := writeKubeconfig(s.T(), newAPIServer(s.T()).URL)
	ctx, cancel := context.WithCancel(context.Background())
	logs := captureLog(s.T())
	done := make(chan error, 1)
	go func() {
		done <- runServer(ctx, nil, appConfig{Kubeconfig: path, Listen: "127.0.0.1:0", LogOperations: true})
	}()
	s.Require().Eventually(func() bool { return strings.Contains(logs.String(), "serving MCP") }, 5*time.Second, 10*time.Millisecond)

	callCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "oplog", Version: "0"}, nil).
		Connect(callCtx, &mcp.StreamableClientTransport{Endpoint: endpointFromLog(logs.String())}, nil)
	s.Require().NoError(err)

	_, err = cs.CallTool(callCtx, &mcp.CallToolParams{Name: k8s.ToolAPIVersions, Arguments: map[string]any{"verbosity": "minimal"}})
	s.Require().NoError(err)
	bad, err := cs.CallTool(callCtx, &mcp.CallToolParams{Name: k8s.ToolGet, Arguments: map[string]any{"verbosity": "minimal", "resource": "pods"}})
	s.Require().NoError(err)
	s.True(bad.IsError)

	s.Require().NoError(cs.Close())
	cancel()
	s.NoError(<-done)

	var ops []string
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		s.Regexp(`^ts=\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z level=(INFO|WARN|ERROR) (event=|op=)`, line, "every line has the common prefix")
		if strings.Contains(line, " op=") {
			ops = append(ops, line)
		}
	}
	s.Require().Len(ops, 2)
	s.Contains(ops[0], "level=INFO op=api_versions namespace=- verbosity=minimal")
	s.Contains(ops[0], "status=OK")
	s.Contains(ops[1], "level=WARN op=get namespace=- resource=pods verbosity=minimal")
	s.Contains(ops[1], "status=FAIL error=")
}

func (s *mainSuite) TestOperationsNotLoggedWhenDisabled() {
	path := writeKubeconfig(s.T(), newAPIServer(s.T()).URL)
	ctx, cancel := context.WithCancel(context.Background())
	logs := captureLog(s.T())
	done := make(chan error, 1)
	go func() {
		done <- runServer(ctx, nil, appConfig{Kubeconfig: path, Listen: "127.0.0.1:0"})
	}()
	s.Require().Eventually(func() bool { return strings.Contains(logs.String(), "serving MCP") }, 5*time.Second, 10*time.Millisecond)
	callCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "quiet", Version: "0"}, nil).
		Connect(callCtx, &mcp.StreamableClientTransport{Endpoint: endpointFromLog(logs.String())}, nil)
	s.Require().NoError(err)
	_, err = cs.CallTool(callCtx, &mcp.CallToolParams{Name: k8s.ToolAPIVersions, Arguments: map[string]any{"verbosity": "minimal"}})
	s.Require().NoError(err)
	s.Require().NoError(cs.Close())
	cancel()
	s.NoError(<-done)
	s.NotContains(logs.String(), " op=")
}

// TestStopWithOpenClientSessionIsCleanExit cancels the server while an MCP
// client session (with its long-lived stream) is still open, as Ctrl-C does.
// The stop must be prompt and must not be reported as an error.
func (s *mainSuite) TestStopWithOpenClientSessionIsCleanExit() {
	path := writeKubeconfig(s.T(), newAPIServer(s.T()).URL)
	ctx, cancel := context.WithCancel(context.Background())
	logs := captureLog(s.T())
	done := make(chan error, 1)
	go func() {
		done <- runServer(ctx, nil, appConfig{Kubeconfig: path, Listen: "127.0.0.1:0"})
	}()
	s.Require().Eventually(func() bool { return strings.Contains(logs.String(), "serving MCP") }, 5*time.Second, 10*time.Millisecond)

	callCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "open", Version: "0"}, nil).
		Connect(callCtx, &mcp.StreamableClientTransport{Endpoint: endpointFromLog(logs.String())}, nil)
	s.Require().NoError(err)
	defer cs.Close()
	_, err = cs.CallTool(callCtx, &mcp.CallToolParams{Name: k8s.ToolAPIVersions, Arguments: map[string]any{"verbosity": "minimal"}})
	s.Require().NoError(err)

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		s.NoError(err)
	case <-time.After(10 * time.Second):
		s.Fail("server did not stop with a client session open")
	}
	s.Less(time.Since(start), shutdownTimeout, "streams must end before the shutdown deadline")
	s.Contains(logs.String(), "shutting down")
	s.Contains(logs.String(), "server stopped")
	s.NotContains(logs.String(), "closing remaining connections")
}
