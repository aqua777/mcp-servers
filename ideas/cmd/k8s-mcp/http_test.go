package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aqua777/krait"
	k8stools "github.com/aqua777/mcp-servers/core/pkg/tools/k8s"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Coverage exceptions (verified by docs/sprints/current/demos/phase1_http.go):
// runHTTPServer's serving path after a successful bind (signal-driven shutdown
// of the real process) and real exposure on non-loopback interfaces.
//
// serveHTTP's `return err` after shutdown (Serve failing with something other
// than http.ErrServerClosed once shutdown has begun) is an exception that is
// not simulable: net/http reports ErrServerClosed for every Accept failure
// after Shutdown has started, so the branch is purely defensive.

const testToken = "s3cret-token"

// ConfigTestSuite covers transport and HTTP configuration parsing.
type ConfigTestSuite struct {
	suite.Suite
}

func TestConfigTestSuite(t *testing.T) {
	suite.Run(t, new(ConfigTestSuite))
}

func (s *ConfigTestSuite) SetupTest() {
	krait.Reset()
	for _, name := range flagEnvVars {
		s.T().Setenv(name, "")
	}
}

func (s *ConfigTestSuite) TestParseTransport() {
	for raw, want := range map[string]string{"": transportStdio, "stdio": transportStdio, "http": transportHTTP} {
		got, err := parseTransport(raw)
		s.Require().NoError(err, raw)
		s.Equal(want, got)
	}
	for _, raw := range []string{"sse", "HTTP", "grpc"} {
		_, err := parseTransport(raw)
		s.Require().Error(err, raw)
		s.Contains(err.Error(), "stdio, http")
	}
}

func (s *ConfigTestSuite) TestIsLoopbackListen() {
	for _, listen := range []string{"127.0.0.1:8080", "localhost:1", "[::1]:80", "127.1.2.3:9"} {
		got, err := isLoopbackListen(listen)
		s.Require().NoError(err, listen)
		s.True(got, listen)
	}
	for _, listen := range []string{"0.0.0.0:8080", "[::]:8080", ":8080", "10.0.0.5:80", "example.com:80"} {
		got, err := isLoopbackListen(listen)
		s.Require().NoError(err, listen)
		s.False(got, listen)
	}
	for _, listen := range []string{"8080", "host:", "host:abc"} {
		_, err := isLoopbackListen(listen)
		s.Error(err, listen)
	}
}

func (s *ConfigTestSuite) TestValidateHTTPConfig() {
	s.NoError(validateHTTPConfig(httpConfig{Listen: "127.0.0.1:8080"}))
	s.NoError(validateHTTPConfig(httpConfig{Listen: "0.0.0.0:8080", Token: "t"}))

	err := validateHTTPConfig(httpConfig{Listen: "0.0.0.0:8080"})
	s.Require().Error(err)
	s.Contains(err.Error(), "--auth-token")
	s.Contains(err.Error(), "reachable from other hosts")

	s.Error(validateHTTPConfig(httpConfig{Listen: "nonsense"}))
}

// configFor parses args through the real command line and returns the result of
// httpConfigFromFlags.
func (s *ConfigTestSuite) configFor(args ...string) (httpConfig, error) {
	krait.Reset()
	var (
		cfg  httpConfig
		cerr error
	)
	err := newAppWithArgs(args, func([]string) error {
		cfg, cerr = httpConfigFromFlags()
		return cerr
	})
	return cfg, err
}

func (s *ConfigTestSuite) TestHTTPConfigFromFlags() {
	cfg, err := s.configFor()
	s.Require().NoError(err)
	s.Equal(httpConfig{Listen: "127.0.0.1:8080", SessionTimeout: 30 * time.Minute}, cfg)

	cfg, err = s.configFor("--listen", "0.0.0.0:9000", "--auth-token", "t")
	s.Require().NoError(err)
	s.Equal(httpConfig{Listen: "0.0.0.0:9000", Token: "t", SessionTimeout: defaultSessionTimeout}, cfg)

	_, err = s.configFor("--listen", "0.0.0.0:9000")
	s.Require().Error(err)
	s.Contains(err.Error(), "--auth-token")

	_, err = s.configFor("--listen", "bogus")
	s.Error(err)
}

func (s *ConfigTestSuite) TestHTTPConfigFromEnv() {
	s.T().Setenv("K8S_LISTEN", "0.0.0.0:9001")
	s.T().Setenv("K8S_MCP_AUTH_TOKEN", "from-env")
	cfg, err := s.configFor()
	s.Require().NoError(err)
	s.Equal("0.0.0.0:9001", cfg.Listen)
	s.Equal("from-env", cfg.Token)
}

func (s *ConfigTestSuite) TestSessionTimeoutFlag() {
	for raw, want := range map[string]time.Duration{"90s": 90 * time.Second, "2h": 2 * time.Hour} {
		cfg, err := s.configFor("--session-timeout", raw)
		s.Require().NoError(err, raw)
		s.Equal(want, cfg.SessionTimeout)
	}
	for _, raw := range []string{"0", "-5s", "abc", "10"} {
		_, err := s.configFor("--session-timeout=" + raw)
		s.Require().Error(err, raw)
		s.Contains(err.Error(), "--session-timeout", raw)
	}
}

func (s *ConfigTestSuite) TestSessionTimeoutFromEnv() {
	s.T().Setenv("K8S_SESSION_TIMEOUT", "45s")
	cfg, err := s.configFor()
	s.Require().NoError(err)
	s.Equal(45*time.Second, cfg.SessionTimeout)

	s.T().Setenv("K8S_SESSION_TIMEOUT", "0")
	_, err = s.configFor()
	s.Error(err)
}

// AuthTestSuite covers bearerAuth and the mux routing.
type AuthTestSuite struct {
	suite.Suite
	calls int
	next  http.Handler
}

func TestAuthTestSuite(t *testing.T) {
	suite.Run(t, new(AuthTestSuite))
}

func (s *AuthTestSuite) SetupTest() {
	s.calls = 0
	s.next = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.calls++
		w.WriteHeader(http.StatusNoContent)
	})
}

func (s *AuthTestSuite) do(h http.Handler, method, path, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func (s *AuthTestSuite) TestAcceptsCorrectToken() {
	h := bearerAuth(testToken, s.next)
	for _, header := range []string{"Bearer " + testToken, "bearer " + testToken, "BEARER " + testToken} {
		s.Equal(http.StatusNoContent, s.do(h, http.MethodPost, "/mcp", header).Code, header)
	}
	s.Equal(3, s.calls)
}

func (s *AuthTestSuite) TestRejectsBadCredentials() {
	h := bearerAuth(testToken, s.next)
	for _, header := range []string{
		"", "Basic xyz", "Bearer", "Bearer ", "Bearer wrong",
		"Bearer " + testToken + "x", "Bearer " + testToken[:len(testToken)-1], testToken,
	} {
		rec := s.do(h, http.MethodPost, "/mcp", header)
		s.Equal(http.StatusUnauthorized, rec.Code, header)
		s.Equal("Bearer", rec.Header().Get("WWW-Authenticate"), header)
		s.Equal("unauthorized\n", rec.Body.String(), header)
		s.NotContains(rec.Body.String(), testToken, header)
		s.NotContains(fmt.Sprint(rec.Header()), testToken, header)
	}
	s.Zero(s.calls)
}

func (s *AuthTestSuite) TestAuthorizedResponseDoesNotEchoToken() {
	h := bearerAuth(testToken, s.next)
	rec := s.do(h, http.MethodPost, "/mcp", "Bearer "+testToken)
	s.Equal(http.StatusNoContent, rec.Code)
	s.NotContains(rec.Body.String(), testToken)
	s.NotContains(fmt.Sprint(rec.Header()), testToken)
}

func (s *AuthTestSuite) TestEmptyTokenDisablesCheck() {
	h := bearerAuth("", s.next)
	s.Equal(http.StatusNoContent, s.do(h, http.MethodPost, "/mcp", "").Code)
	s.Equal(http.StatusNoContent, s.do(h, http.MethodPost, "/mcp", "Bearer anything").Code)
	s.Equal(2, s.calls)
}

func (s *AuthTestSuite) TestMuxRouting() {
	mux := newHTTPMux(s.next, testToken)

	rec := s.do(mux, http.MethodGet, "/healthz", "")
	s.Equal(http.StatusOK, rec.Code)
	s.Equal("ok", rec.Body.String())

	s.Equal(http.StatusMethodNotAllowed, s.do(mux, http.MethodPost, "/healthz", "").Code)
	s.Equal(http.StatusNotFound, s.do(mux, http.MethodGet, "/nope", "").Code)
	s.Zero(s.calls, "healthz and unknown paths never reach the MCP handler")

	s.Equal(http.StatusUnauthorized, s.do(mux, http.MethodPost, "/mcp", "").Code)
	s.Zero(s.calls)
	s.Equal(http.StatusNoContent, s.do(mux, http.MethodPost, "/mcp", "Bearer "+testToken).Code)
	s.Equal(1, s.calls)
}

// TestMuxPathVariants pins how near-miss paths behave: without a valid token
// none may reach the MCP handler, and with one only variants that the mux maps
// to exactly /mcp may.
func (s *AuthTestSuite) TestMuxPathVariants() {
	mux := newHTTPMux(s.next, testToken)
	variants := []struct {
		path        string
		noToken     int  // status without a token
		withToken   int  // status with a valid token
		reachesNext bool // whether the valid-token request reaches the handler
	}{
		{"/mcp?q=1", http.StatusUnauthorized, http.StatusNoContent, true},
		{"/mcp/", http.StatusNotFound, http.StatusNotFound, false},
		{"/MCP", http.StatusNotFound, http.StatusNotFound, false},
		{"/mcp/x", http.StatusNotFound, http.StatusNotFound, false},
		{"//mcp", http.StatusTemporaryRedirect, http.StatusTemporaryRedirect, false},
	}
	for _, v := range variants {
		before := s.calls
		s.Equal(v.noToken, s.do(mux, http.MethodPost, v.path, "").Code, v.path)
		s.Equal(v.noToken, s.do(mux, http.MethodPost, v.path, "Bearer wrong").Code, v.path)
		s.Equal(before, s.calls, "%s must not reach the handler without a token", v.path)

		s.Equal(v.withToken, s.do(mux, http.MethodPost, v.path, "Bearer "+testToken).Code, v.path)
		if v.reachesNext {
			s.Equal(before+1, s.calls, v.path)
		} else {
			s.Equal(before, s.calls, v.path)
		}
	}
}

// apiRecorder is a fake kube-apiserver that records request methods.
type apiRecorder struct {
	*httptest.Server
	mu      sync.Mutex
	methods []string
}

func newAPIRecorder(t *testing.T) *apiRecorder {
	t.Helper()
	a := &apiRecorder{}
	a.Server = httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(a.Close)
	return a
}

func (a *apiRecorder) serve(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.methods = append(a.methods, r.Method)
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api":
		_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
	case "/apis":
		_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`))
	case "/api/v1":
		_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"pods","kind":"Pod","namespaced":true,"verbs":["get","list"]}]}`))
	default:
		_, _ = w.Write([]byte(`{}`))
	}
}

func (a *apiRecorder) recordedMethods() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.methods...)
}

// writeKubeconfig writes a kubeconfig with contexts a, b and c (current: a)
// that all point at server.
func writeKubeconfig(t *testing.T, server string) string {
	t.Helper()
	return writeKubeconfigAs(t, server, "u")
}

// writeKubeconfigAs is writeKubeconfig with a chosen kubeconfig user name.
func writeKubeconfigAs(t *testing.T, server, user string) string {
	t.Helper()
	cfg := clientcmdapi.NewConfig()
	cfg.CurrentContext = "a"
	cfg.Clusters["cl"] = &clientcmdapi.Cluster{Server: server}
	cfg.AuthInfos[user] = &clientcmdapi.AuthInfo{Token: "t"}
	for _, name := range []string{"a", "b", "c"} {
		cfg.Contexts[name] = &clientcmdapi.Context{Cluster: "cl", AuthInfo: user}
	}
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := clientcmd.WriteToFile(*cfg, path); err != nil {
		t.Fatal(err)
	}
	return path
}

// tokenTransport adds a bearer token to every request.
type tokenTransport struct {
	token string
}

func (t tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.token)
	return http.DefaultTransport.RoundTrip(r)
}

// SessionTestSuite exercises the real handler end to end.
type SessionTestSuite struct {
	suite.Suite
	api    *apiRecorder
	logs   *bytes.Buffer
	server *httptest.Server
}

func TestSessionTestSuite(t *testing.T) {
	suite.Run(t, new(SessionTestSuite))
}

func (s *SessionTestSuite) SetupTest() {
	s.api = newAPIRecorder(s.T())
	s.start(k8stools.Options{Kubeconfig: writeKubeconfig(s.T(), s.api.URL)})
}

func (s *SessionTestSuite) start(opts k8stools.Options) {
	s.logs = &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(s.logs, nil))
	handler := newMCPHandler(context.Background(), opts, time.Minute, logger)
	s.server = httptest.NewServer(newHTTPMux(handler, testToken))
	s.T().Cleanup(s.server.Close)
}

func (s *SessionTestSuite) connect(token string) *mcp.ClientSession {
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   s.server.URL + "/mcp",
		HTTPClient: &http.Client{Transport: tokenTransport{token: token}},
	}, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })
	return session
}

func (s *SessionTestSuite) call(session *mcp.ClientSession, tool string, args map[string]any) string {
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	s.Require().NoError(err)
	text := res.Content[0].(*mcp.TextContent).Text
	s.False(res.IsError, text)
	return text
}

// activeContext returns the name of the context marked active in a
// k8s_list_contexts reply.
func activeContext(listing string) string {
	for _, line := range strings.Split(listing, "\n") {
		if rest, ok := strings.CutPrefix(line, "* "); ok {
			return strings.Fields(rest)[0]
		}
	}
	return ""
}

func (s *SessionTestSuite) TestContextSwitchIsPerSession() {
	one := s.connect(testToken)
	two := s.connect(testToken)
	s.Equal("a", activeContext(s.call(one, k8stools.ToolListContexts, nil)))
	s.Equal("a", activeContext(s.call(two, k8stools.ToolListContexts, nil)))

	s.call(one, k8stools.ToolUseContext, map[string]any{"name": "b"})

	s.Equal("b", activeContext(s.call(one, k8stools.ToolListContexts, nil)))
	s.Equal("a", activeContext(s.call(two, k8stools.ToolListContexts, nil)))
	three := s.connect(testToken)
	s.Equal("a", activeContext(s.call(three, k8stools.ToolListContexts, nil)))
}

func (s *SessionTestSuite) TestWrongTokenCannotConnect() {
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	_, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   s.server.URL + "/mcp",
		HTTPClient: &http.Client{Transport: tokenTransport{token: "wrong"}},
	}, nil)
	s.Error(err)
}

func (s *SessionTestSuite) TestOnlyReadRequestsReachAPIServer() {
	session := s.connect(testToken)
	s.Require().Empty(s.api.recordedMethods(), "connecting alone must not reach the API server")

	s.call(session, k8stools.ToolAPIResources, nil)
	afterAPIResources := len(s.api.recordedMethods())
	s.Require().NotZero(afterAPIResources, "k8s_api_resources must reach the fake API server")

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: k8stools.ToolGetResources, Arguments: map[string]any{"kind": "pods", "namespace": "default"},
	})
	s.Require().NoError(err)
	s.Require().NotNil(res)
	s.False(res.IsError, "k8s_get_resources must succeed against the fake API server")
	s.NotEmpty(res.Content, "k8s_get_resources must return content")
	s.Greater(len(s.api.recordedMethods()), afterAPIResources, "k8s_get_resources must reach the fake API server")

	for _, m := range s.api.recordedMethods() {
		s.Equal(http.MethodGet, m)
	}
}

// TestTokenNeverAppearsInLogsOrResponses runs authorized, unauthorized and
// bad-scheme requests against the real handler and scans the logs and every
// response body and header for the token.
func (s *SessionTestSuite) TestTokenNeverAppearsInLogsOrResponses() {
	session := s.connect(testToken)
	s.call(session, k8stools.ToolListContexts, nil)

	for _, authorization := range []string{"", "Bearer wrong", "Basic " + testToken, testToken, "Bearer " + testToken} {
		req, err := http.NewRequest(http.MethodPost, s.server.URL+"/mcp", strings.NewReader(initializeBody))
		s.Require().NoError(err)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		s.Require().NoError(err)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		s.NotContains(string(body), testToken, authorization)
		s.NotContains(fmt.Sprint(resp.Header), testToken, authorization)
	}
	s.NotContains(s.logs.String(), testToken)
}

func (s *SessionTestSuite) TestSessionCreationFailureIsLogged() {
	s.start(k8stools.Options{Kubeconfig: filepath.Join(s.T().TempDir(), "missing")})

	req, err := http.NewRequest(http.MethodPost, s.server.URL+"/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
	s.Require().NoError(err)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	s.Require().NoError(err)
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	s.Equal(http.StatusBadRequest, resp.StatusCode)
	s.Contains(s.logs.String(), "cannot create session server")
	s.Contains(s.logs.String(), "missing")
}

// ServeTestSuite covers serveHTTP and runHTTPServer.
type ServeTestSuite struct {
	suite.Suite
}

func TestServeTestSuite(t *testing.T) {
	suite.Run(t, new(ServeTestSuite))
}

// serve starts serveHTTP on a loopback listener and returns its address, the
// cancel function and a channel carrying its result.
func (s *ServeTestSuite) serve(h http.Handler) (string, context.CancelFunc, <-chan error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	ctx, cancel := context.WithCancel(context.Background())
	s.T().Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- serveHTTP(ctx, ln, h) }()
	return "http://" + ln.Addr().String(), cancel, done
}

func (s *ServeTestSuite) TestReturnsNilOnCancel() {
	_, cancel, done := s.serve(http.NewServeMux())
	cancel()
	select {
	case err := <-done:
		s.NoError(err)
	case <-time.After(2 * time.Second):
		s.Fail("serveHTTP did not return")
	}
}

func (s *ServeTestSuite) TestInFlightRequestCompletes() {
	started := make(chan struct{})
	url, cancel, done := s.serve(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte("finished"))
	}))
	body := make(chan string, 1)
	go func() {
		resp, err := http.Get(url)
		if err != nil {
			body <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		body <- string(b)
	}()
	<-started
	cancel()

	s.Equal("finished", <-body)
	s.NoError(<-done)
}

func (s *ServeTestSuite) TestStuckHandlerDoesNotBlockShutdown() {
	started := make(chan struct{})
	release := make(chan struct{})
	s.T().Cleanup(func() { close(release) })
	url, cancel, done := s.serve(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	}))
	go func() {
		if resp, err := http.Get(url); err == nil {
			resp.Body.Close()
		}
	}()
	<-started
	begin := time.Now()
	cancel()

	select {
	case err := <-done:
		s.NoError(err)
		s.GreaterOrEqual(time.Since(begin), shutdownGrace-time.Second)
	case <-time.After(shutdownGrace + 3*time.Second):
		s.Fail("shutdown blocked beyond grace period")
	}
}

func (s *ServeTestSuite) TestServeErrorIsReturned() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	s.Require().NoError(ln.Close())
	s.Error(serveHTTP(context.Background(), ln, http.NewServeMux()))
}

func (s *ServeTestSuite) TestRunHTTPServerRejectsExposedBindWithoutToken() {
	probe, err := net.Listen("tcp", "0.0.0.0:0")
	s.Require().NoError(err)
	addr := probe.Addr().String()
	s.Require().NoError(probe.Close())

	err = runHTTPServer(context.Background(), httpConfig{Listen: addr, SessionTimeout: time.Minute}, k8stools.Options{})
	s.Require().Error(err)
	s.Contains(err.Error(), "--auth-token")

	ln, err := net.Listen("tcp", addr)
	s.Require().NoError(err, "nothing may be bound after validation failure")
	s.NoError(ln.Close())
}

func (s *ServeTestSuite) TestRunHTTPServerBindFailure() {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer busy.Close()
	addr := busy.Addr().String()

	err = runHTTPServer(context.Background(), httpConfig{Listen: addr, SessionTimeout: time.Minute}, k8stools.Options{})
	s.Require().Error(err)
	s.Contains(err.Error(), addr)
}

func (s *ServeTestSuite) TestRunHTTPServerServesAndStopsOnCancel() {
	addrs := make(chan string, 1)
	orig := listenTCP
	listenTCP = func(address string) (net.Listener, error) {
		ln, err := orig(address)
		if err == nil {
			addrs <- ln.Addr().String()
		}
		return ln, err
	}
	s.T().Cleanup(func() { listenTCP = orig })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runHTTPServer(ctx, httpConfig{Listen: "127.0.0.1:0", Token: testToken, SessionTimeout: time.Minute}, k8stools.Options{})
	}()

	var addr string
	select {
	case addr = <-addrs:
	case <-time.After(5 * time.Second):
		s.FailNow("server did not bind")
	}
	resp, err := http.Get("http://" + addr + "/healthz")
	s.Require().NoError(err)
	_ = resp.Body.Close()
	s.Equal(http.StatusOK, resp.StatusCode)

	cancel()
	select {
	case err := <-done:
		s.NoError(err)
	case <-time.After(10 * time.Second):
		s.FailNow("server did not stop")
	}
}

// LifecycleTestSuite drives the real MCP handler with raw HTTP requests to
// observe session expiry, the Host-header guard and shutdown with open streams.
type LifecycleTestSuite struct {
	suite.Suite
	base string
}

func TestLifecycleTestSuite(t *testing.T) {
	suite.Run(t, new(LifecycleTestSuite))
}

const (
	initializeBody  = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
	initializedBody = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	pingBody        = `{"jsonrpc":"2.0","id":2,"method":"ping"}`
)

// newHandler builds the real MCP handler behind the mux against a fake API server.
func (s *LifecycleTestSuite) newHandler(timeout time.Duration) http.Handler {
	api := newAPIRecorder(s.T())
	opts := k8stools.Options{Kubeconfig: writeKubeconfig(s.T(), api.URL)}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return newHTTPMux(newMCPHandler(context.Background(), opts, timeout, logger), testToken)
}

// start serves the handler on a loopback httptest server.
func (s *LifecycleTestSuite) start(timeout time.Duration) {
	server := httptest.NewServer(s.newHandler(timeout))
	s.T().Cleanup(server.Close)
	s.base = server.URL
}

// do sends an authenticated request; host overrides the Host header when set.
func (s *LifecycleTestSuite) do(method, body, sessionID, host string) *http.Response {
	req, err := http.NewRequest(method, s.base+"/mcp", strings.NewReader(body))
	s.Require().NoError(err)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	if method == http.MethodGet {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json, text/event-stream")
	}
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	s.Require().NoError(err)
	return resp
}

// status sends a request and returns its status code after draining the body.
func (s *LifecycleTestSuite) status(body, sessionID, host string) int {
	resp := s.do(http.MethodPost, body, sessionID, host)
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// initialize opens a session and returns its ID.
func (s *LifecycleTestSuite) initialize(host string) string {
	resp := s.do(http.MethodPost, initializeBody, "", host)
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	s.Require().Equal(http.StatusOK, resp.StatusCode)
	id := resp.Header.Get("Mcp-Session-Id")
	s.Require().NotEmpty(id)
	s.Equal(http.StatusAccepted, s.status(initializedBody, id, host))
	return id
}

func (s *LifecycleTestSuite) TestIdleSessionExpires() {
	s.start(200 * time.Millisecond)
	id := s.initialize("")
	s.Equal(http.StatusOK, s.status(pingBody, id, ""))

	// Waiting longer than the timeout cannot flake; polling would keep the
	// session alive, so a single generous wait is used instead.
	time.Sleep(2 * time.Second)

	s.Equal(http.StatusNotFound, s.status(pingBody, id, ""), "idle session must be gone")
	s.NotEmpty(s.initialize(""), "a fresh session works")
}

func (s *LifecycleTestSuite) TestActiveSessionStaysAlive() {
	// Total runtime (10 x 200ms) exceeds the timeout, while each gap is a fifth
	// of it (800ms of slack per request), so only activity keeps the session.
	const timeout = time.Second
	s.start(timeout)
	id := s.initialize("")
	begin := time.Now()
	for i := 0; i < 10; i++ {
		time.Sleep(200 * time.Millisecond)
		s.Equal(http.StatusOK, s.status(pingBody, id, ""), "request %d", i)
	}
	s.Greater(time.Since(begin), timeout, "test must outlast one timeout window to be meaningful")
}

func (s *LifecycleTestSuite) TestHostGuardRejectsForeignHost() {
	s.start(time.Minute)

	resp := s.do(http.MethodPost, initializeBody, "", "evil.example")
	defer resp.Body.Close()
	s.Equal(http.StatusForbidden, resp.StatusCode, "guard applies even with a valid token")
	s.Empty(resp.Header.Get("Mcp-Session-Id"), "no session may be created")

	// The guard also protects an established session and other methods.
	id := s.initialize("")
	s.Equal(http.StatusForbidden, s.status(pingBody, id, "evil.example"))
	stream := s.do(http.MethodGet, "", id, "evil.example")
	defer stream.Body.Close()
	s.Equal(http.StatusForbidden, stream.StatusCode)
	s.Equal(http.StatusOK, s.status(pingBody, id, ""), "session itself is unaffected")

	_, port, err := net.SplitHostPort(strings.TrimPrefix(s.base, "http://"))
	s.Require().NoError(err)
	for _, host := range []string{"127.0.0.1:" + port, "localhost:" + port} {
		s.NotEmpty(s.initialize(host), host)
	}
}

func (s *LifecycleTestSuite) TestShutdownWithOpenEventStream() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serveHTTP(ctx, ln, s.newHandler(time.Minute)) }()
	s.base = "http://" + ln.Addr().String()

	id := s.initialize("")
	stream := s.do(http.MethodGet, "", id, "")
	defer stream.Body.Close()
	s.Require().Equal(http.StatusOK, stream.StatusCode)
	s.Require().Contains(stream.Header.Get("Content-Type"), "text/event-stream")

	begin := time.Now()
	cancel()
	select {
	case err := <-done:
		s.NoError(err)
		s.Less(time.Since(begin), shutdownGrace+2*time.Second)
	case <-time.After(shutdownGrace + 3*time.Second):
		s.Fail("open event stream blocked shutdown")
	}
}

// operationLogMarker is the log message of one operation record.
const operationLogMarker = "k8s operation"

// userMarker is a kubeconfig user name that must never reach the output.
const userMarker = "user-marker-7731"

// operationLines returns the operation-log lines of out.
func operationLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, operationLogMarker) {
			lines = append(lines, line)
		}
	}
	return lines
}

// logField returns the value of key=value in a text-format log line, or "".
func logField(line, key string) string {
	for _, field := range strings.Fields(line) {
		if v, ok := strings.CutPrefix(field, key+"="); ok {
			return v
		}
	}
	return ""
}

// OperationLogTestSuite runs the real runHTTPServer and inspects the process
// stdout and stderr it produces.
type OperationLogTestSuite struct {
	suite.Suite
	api        *apiRecorder
	kubeconfig string
}

func TestOperationLogTestSuite(t *testing.T) {
	suite.Run(t, new(OperationLogTestSuite))
}

func (s *OperationLogTestSuite) SetupTest() {
	s.api = newAPIRecorder(s.T())
	s.kubeconfig = writeKubeconfigAs(s.T(), s.api.URL, userMarker)
}

// run starts runHTTPServer on a free port with the token, calls drive with the
// base URL, stops the server and returns what it wrote to stdout and stderr.
func (s *OperationLogTestSuite) run(drive func(base string)) (stdout, stderr string) {
	addrs := make(chan string, 1)
	orig := listenTCP
	listenTCP = func(address string) (net.Listener, error) {
		ln, err := orig(address)
		if err == nil {
			addrs <- ln.Addr().String()
		}
		return ln, err
	}
	s.T().Cleanup(func() { listenTCP = orig })

	return captureStd(s.T(), func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		cfg := httpConfig{Listen: "127.0.0.1:0", Token: testToken, SessionTimeout: time.Minute}
		go func() { done <- runHTTPServer(ctx, cfg, k8stools.Options{Kubeconfig: s.kubeconfig}) }()
		select {
		case addr := <-addrs:
			drive("http://" + addr)
		case <-time.After(5 * time.Second):
			s.FailNow("server did not bind")
		}
		cancel()
		select {
		case err := <-done:
			s.NoError(err)
		case <-time.After(10 * time.Second):
			s.FailNow("server did not stop")
		}
	})
}

// connect opens an authorized MCP session against base.
func (s *OperationLogTestSuite) connect(base string) *mcp.ClientSession {
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   base + "/mcp",
		HTTPClient: &http.Client{Transport: tokenTransport{token: testToken}},
	}, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })
	return session
}

// call invokes tool and requires a successful result.
func (s *OperationLogTestSuite) call(session *mcp.ClientSession, tool string, args map[string]any) {
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	s.Require().NoError(err)
	s.Require().False(res.IsError, tool)
}

func (s *OperationLogTestSuite) TestNewOperationLoggerWritesTextRecords() {
	var buf bytes.Buffer
	logger := newOperationLogger(&buf)
	logger.Debug("dropped")
	logger.Info(operationLogMarker, "tool", "x")

	out := buf.String()
	s.NotContains(out, "dropped")
	s.Equal(1, strings.Count(out, "\n"))
	for _, want := range []string{"time=", "level=INFO", `msg="k8s operation"`, "tool=x"} {
		s.Contains(out, want)
	}
}

func (s *OperationLogTestSuite) TestOneLinePerCallAndNoLeaks() {
	var sessionIDs []string
	stdout, stderr := s.run(func(base string) {
		session := s.connect(base)
		sessionIDs = append(sessionIDs, session.ID())
		s.call(session, k8stools.ToolListContexts, nil)
		s.call(session, k8stools.ToolGetResources, map[string]any{"kind": "pods", "namespace": "default"})
	})

	lines := operationLines(stdout)
	s.Require().Len(lines, 2, stdout)
	s.Equal("k8s_list_contexts", logField(lines[0], "tool"))
	s.Equal("k8s_get_resources", logField(lines[1], "tool"))
	for _, line := range lines {
		s.Equal("ok", logField(line, "outcome"), line)
		s.NotEmpty(logField(line, "duration"), line)
	}

	s.Require().NotEmpty(sessionIDs[0])
	apiHost := strings.TrimPrefix(s.api.URL, "http://")
	for _, secret := range []string{testToken, sessionIDs[0], apiHost, userMarker} {
		s.NotContains(stdout, secret)
		s.NotContains(stderr, secret)
	}
}

func (s *OperationLogTestSuite) TestSessionsHaveOwnTagAndContext() {
	stdout, _ := s.run(func(base string) {
		a, b := s.connect(base), s.connect(base)
		s.call(a, k8stools.ToolUseContext, map[string]any{"name": "b"})
		s.call(a, k8stools.ToolListContexts, nil)
		s.call(b, k8stools.ToolListContexts, nil)
	})

	lines := operationLines(stdout)
	s.Require().Len(lines, 3, stdout)
	var tagA string
	for _, line := range lines {
		if logField(line, "tool") == "k8s_use_context" {
			tagA = logField(line, "session")
			s.Equal("a", logField(line, "context"))
			s.Equal("b", logField(line, "target_context"))
		}
	}
	s.Require().NotEmpty(tagA, "session A line missing")
	var listA, listB string
	for _, line := range lines {
		if logField(line, "tool") != "k8s_list_contexts" {
			continue
		}
		if logField(line, "session") == tagA {
			listA = line
		} else {
			listB = line
		}
	}
	s.Require().NotEmpty(listA, "session A list line missing")
	s.Require().NotEmpty(listB, "session B line missing")
	tagB := logField(listB, "session")
	s.NotEmpty(tagB)
	s.NotEqual(tagA, tagB)
	s.Equal("b", logField(listA, "context"), listA)
	s.Equal("a", logField(listB, "context"), listB)
}

func (s *OperationLogTestSuite) TestUnauthorizedAndHealthzAreNotLogged() {
	stdout, _ := s.run(func(base string) {
		resp, err := http.Post(base+"/mcp", "application/json", strings.NewReader(initializeBody))
		s.Require().NoError(err)
		_ = resp.Body.Close()
		s.Equal(http.StatusUnauthorized, resp.StatusCode)

		resp, err = http.Get(base + "/healthz")
		s.Require().NoError(err)
		_ = resp.Body.Close()
		s.Equal(http.StatusOK, resp.StatusCode)
	})
	s.Empty(operationLines(stdout), stdout)
}

func (s *OperationLogTestSuite) TestStdioDispatchHasNoOperationLogger() {
	var gotOpts any
	orig := runStdio
	runStdio = func(_ context.Context, _ string, opts any) error {
		gotOpts = opts
		return nil
	}
	s.T().Cleanup(func() { runStdio = orig })

	var err error
	stdout, _ := captureStd(s.T(), func() {
		err = newAppWithArgs(nil, func([]string) error {
			return serveTransport(context.Background(), k8stools.Options{Kubeconfig: s.kubeconfig})
		})
	})
	s.Require().NoError(err)
	s.Empty(stdout)
	opts, ok := gotOpts.(k8stools.Options)
	s.Require().True(ok)
	s.Nil(opts.OperationLogger)
}
