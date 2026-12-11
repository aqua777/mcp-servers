package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aqua777/krait"
	"github.com/aqua777/mcp-servers/common"
	k8stools "github.com/aqua777/mcp-servers/core/pkg/tools/k8s"
	"github.com/stretchr/testify/suite"
	"k8s.io/klog/v2"
)

// Coverage exceptions (verified manually): runK8sServer's happy path past
// argument and flag validation (needs a live kubeconfig and stdio session),
// main's os.Exit path, and signal-driven shutdown.

type MainTestSuite struct {
	suite.Suite
}

func TestMainTestSuite(t *testing.T) {
	suite.Run(t, new(MainTestSuite))
}

var flagEnvVars = []string{
	"K8S_CONTEXT", "K8S_ALLOWED_CONTEXTS", "K8S_ALLOWED_NAMESPACES", "K8S_OUTPUT_FORMAT",
	"K8S_AI_MODE", "K8S_REQUEST_TIMEOUT", "K8S_TRANSPORT", "K8S_LISTEN", "K8S_MCP_AUTH_TOKEN", "K8S_SESSION_TIMEOUT",
}

// SetupTest clears krait state and any ambient K8S_* variables.
func (s *MainTestSuite) SetupTest() {
	krait.Reset()
	for _, name := range flagEnvVars {
		s.T().Setenv(name, "")
		s.Require().NoError(os.Unsetenv(name))
	}
}

// newAppWithArgs runs the real command line with args and the given run function.
func newAppWithArgs(args []string, run func([]string) error) error {
	krait.Reset()
	origArgs := os.Args
	os.Args = append([]string{"k8s-mcp"}, args...)
	defer func() { os.Args = origArgs }()
	return newApp(run).Execute()
}

// parse runs the real command line with args and returns the resulting Options.
func (s *MainTestSuite) parse(args ...string) (k8stools.Options, error) {
	var (
		opts k8stools.Options
		perr error
	)
	err := newAppWithArgs(args, func([]string) error {
		opts, perr = optionsFromFlags()
		return perr
	})
	return opts, err
}

func (s *MainTestSuite) TestDefaults() {
	opts, err := s.parse()
	s.Require().NoError(err)
	s.Equal(k8stools.Options{OutputFormat: "text"}, opts)
}

func (s *MainTestSuite) TestFlagsPopulateOptions() {
	opts, err := s.parse(
		"--kubeconfig", "/tmp/kc", "--context", "dev",
		"--allowed-contexts", "dev", "--allowed-contexts", "stage",
		"--allowed-namespaces", "a,b",
		"-o", "json", "-a",
		"--request-timeout", "5s", "--default-tail-lines", "50",
		"--max-log-bytes", "1000", "--max-output-bytes", "2000",
	)
	s.Require().NoError(err)
	s.Equal(k8stools.Options{
		Kubeconfig:        "/tmp/kc",
		Context:           "dev",
		AllowedContexts:   []string{"dev", "stage"},
		AllowedNamespaces: []string{"a", "b"},
		OutputFormat:      "json",
		AIMode:            true,
		RequestTimeout:    5 * time.Second,
		DefaultTailLines:  50,
		MaxLogBytes:       1000,
		MaxOutputBytes:    2000,
	}, opts)
}

func (s *MainTestSuite) TestEnvVarsPopulateOptions() {
	s.T().Setenv("K8S_CONTEXT", "prod")
	s.T().Setenv("K8S_ALLOWED_CONTEXTS", "prod,dev")
	s.T().Setenv("K8S_ALLOWED_NAMESPACES", "x")
	s.T().Setenv("K8S_OUTPUT_FORMAT", "json")
	s.T().Setenv("K8S_AI_MODE", "true")
	s.T().Setenv("K8S_REQUEST_TIMEOUT", "7s")
	opts, err := s.parse()
	s.Require().NoError(err)
	s.Equal(k8stools.Options{
		Context:           "prod",
		AllowedContexts:   []string{"prod", "dev"},
		AllowedNamespaces: []string{"x"},
		OutputFormat:      "json",
		AIMode:            true,
		RequestTimeout:    7 * time.Second,
	}, opts)
}

func (s *MainTestSuite) TestKubeconfigEnvIsLeftToLoadingRules() {
	s.T().Setenv("KUBECONFIG", "/a:/b")
	opts, err := s.parse()
	s.Require().NoError(err)
	s.Empty(opts.Kubeconfig, "KUBECONFIG lists are resolved by client-go loading rules")
}

func (s *MainTestSuite) TestInvalidValuesRejected() {
	cases := map[string][]string{
		"output yaml":      {"--output", "yaml"},
		"timeout zero":     {"--request-timeout=0"},
		"timeout negative": {"--request-timeout=-1s"},
		"tail negative":    {"--default-tail-lines=-1"},
		"tail zero":        {"--default-tail-lines=0"},
		"log bytes zero":   {"--max-log-bytes=0"},
		"out bytes zero":   {"--max-output-bytes=0"},
		"timeout garbage":  {"--request-timeout=soon"},
		"tail garbage":     {"--default-tail-lines=many"},
	}
	for name, args := range cases {
		s.Run(name, func() {
			_, err := s.parse(args...)
			s.Error(err)
		})
	}
}

func (s *MainTestSuite) TestInvalidEnvValueRejected() {
	s.T().Setenv("K8S_REQUEST_TIMEOUT", "0")
	_, err := s.parse()
	s.Error(err)
}

func (s *MainTestSuite) TestPositionalArgumentsRejected() {
	err := runK8sServer([]string{"extra"})
	s.Require().Error(err)
	s.Contains(err.Error(), "positional")
}

func (s *MainTestSuite) TestRunFailsClearlyOnMissingKubeconfig() {
	krait.Reset()
	origArgs := os.Args
	os.Args = []string{"k8s-mcp", "--kubeconfig", s.T().TempDir() + "/missing"}
	defer func() { os.Args = origArgs }()
	err := newApp(runK8sServer).Execute()
	s.Require().Error(err)
	s.Contains(err.Error(), "error running k8s server")
}

func (s *MainTestSuite) TestTransportFlagMapping() {
	var got string
	run := func([]string) error {
		got = krait.GetString(keyTransport)
		return nil
	}
	s.Require().NoError(newAppWithArgs(nil, run))
	s.Equal(transportStdio, got)

	s.Require().NoError(newAppWithArgs([]string{"--transport", "http"}, run))
	s.Equal(transportHTTP, got)

	s.T().Setenv("K8S_TRANSPORT", "http")
	s.Require().NoError(newAppWithArgs(nil, run))
	s.Equal(transportHTTP, got)
}

func (s *MainTestSuite) TestDefaultTransportDispatchesToStdio() {
	var gotName string
	var gotOpts any
	orig := runStdio
	runStdio = func(_ context.Context, name string, opts any) error {
		gotName, gotOpts = name, opts
		return nil
	}
	s.T().Cleanup(func() { runStdio = orig })

	opts := k8stools.Options{Context: "x"}
	run := func([]string) error { return serveTransport(context.Background(), opts) }
	s.Require().NoError(newAppWithArgs(nil, run))
	s.Equal(common.MCP_K8s, gotName)
	s.Equal(opts, gotOpts)
}

func (s *MainTestSuite) TestHTTPTransportDispatchesToHTTPServer() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled: the server binds, then stops at once
	run := func([]string) error { return serveTransport(ctx, k8stools.Options{}) }
	s.NoError(newAppWithArgs([]string{"--transport", "http", "--listen", "127.0.0.1:0"}, run))
}

func (s *MainTestSuite) TestRunRejectsUnknownTransport() {
	err := newAppWithArgs([]string{"--transport", "sse"}, runK8sServer)
	s.Require().Error(err)
	s.Contains(err.Error(), "error running k8s server")
	s.Contains(err.Error(), "stdio, http")
}

func (s *MainTestSuite) TestRunHTTPRejectsExposedBindWithoutToken() {
	err := newAppWithArgs([]string{"--transport", "http", "--listen", "0.0.0.0:0"}, runK8sServer)
	s.Require().Error(err)
	s.Contains(err.Error(), "--auth-token")
}

func (s *MainTestSuite) TestRunRejectsInvalidFlagsBeforeStarting() {
	krait.Reset()
	origArgs := os.Args
	os.Args = []string{"k8s-mcp", "--output", "yaml"}
	defer func() { os.Args = origArgs }()
	s.Error(newApp(runK8sServer).Execute())
}

func (s *MainTestSuite) TestSplitList() {
	s.Equal([]string{"a", "b", "c"}, splitList([]string{"a, b", "", "c,"}))
	s.Empty(splitList(nil))
}

func (s *MainTestSuite) TestKlogNeverReachesStdout() {
	origOut, origErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	s.Require().NoError(err)
	errR, errW, err := os.Pipe()
	s.Require().NoError(err)
	os.Stdout, os.Stderr = outW, errW
	defer func() { os.Stdout, os.Stderr = origOut, origErr }()

	redirectKlog(os.Stderr)
	klog.Info("hello from klog")
	klog.Flush()

	os.Stdout, os.Stderr = origOut, origErr
	s.Require().NoError(outW.Close())
	s.Require().NoError(errW.Close())
	stdout, _ := io.ReadAll(outR)
	stderr, _ := io.ReadAll(errR)
	s.Empty(stdout)
	s.True(bytes.Contains(stderr, []byte("hello from klog")), "stderr: %q", stderr)

	// Restore klog's default sink for later tests.
	klog.SetOutput(origErr)
}

// captureStd runs fn with os.Stdout and os.Stderr replaced by pipes and returns
// what was written to each.
func captureStd(t *testing.T, fn func()) (stdout, stderr string) {
	t.Helper()
	origOut, origErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer outR.Close()
	defer errR.Close()
	drain := func(r *os.File) chan []byte {
		ch := make(chan []byte, 1)
		go func() { b, _ := io.ReadAll(r); ch <- b }()
		return ch
	}
	outCh, errCh := drain(outR), drain(errR)
	os.Stdout, os.Stderr = outW, errW
	func() {
		defer func() {
			os.Stdout, os.Stderr = origOut, origErr
			_ = outW.Close()
			_ = errW.Close()
		}()
		fn()
	}()
	o, e := <-outCh, <-errCh
	return string(o), string(e)
}

// warnings runs the real command line with args and returns the count and text
// written by warnIgnoredHTTPFlags.
func (s *MainTestSuite) warnings(args ...string) (int, string) {
	var (
		n   int
		buf bytes.Buffer
	)
	s.Require().NoError(newAppWithArgs(args, func([]string) error {
		n = warnIgnoredHTTPFlags(&buf)
		return nil
	}))
	return n, buf.String()
}

func (s *MainTestSuite) TestWarnIgnoredHTTPFlags() {
	n, text := s.warnings()
	s.Zero(n)
	s.Empty(text)

	n, text = s.warnings("--listen", ":9999")
	s.Equal(1, n)
	s.Contains(text, "--listen")
	s.Contains(text, "ignored in stdio mode")

	n, text = s.warnings("--listen", ":9999", "--auth-token", "x", "--session-timeout", "1m")
	s.Equal(3, n)
	s.Equal(3, strings.Count(text, "ignored in stdio mode"))
	for _, flag := range []string{"--listen", "--auth-token", "--session-timeout"} {
		s.Contains(text, flag)
	}

	s.T().Setenv("K8S_MCP_AUTH_TOKEN", "from-env")
	n, _ = s.warnings()
	s.Equal(1, n, "env-supplied values count as supplied")
}

func (s *MainTestSuite) TestStdioWithHTTPFlagsWarnsAndStillServes() {
	called := false
	orig := runStdio
	runStdio = func(context.Context, string, any) error {
		called = true
		return nil
	}
	s.T().Cleanup(func() { runStdio = orig })

	var err error
	stdout, stderr := captureStd(s.T(), func() {
		err = newAppWithArgs([]string{"--transport", "stdio", "--auth-token", testToken}, func([]string) error {
			return serveTransport(context.Background(), k8stools.Options{})
		})
	})
	s.Require().NoError(err)
	s.True(called, "stdio server must still run")
	s.Empty(stdout)
	s.Equal(1, strings.Count(stderr, "ignored in stdio mode"))
	s.Contains(stderr, "--auth-token")
	s.NotContains(stderr, testToken, "warning names the flag, never its value")
	s.NotContains(stdout, testToken)
}

func (s *MainTestSuite) TestHTTPModeEmitsNoIgnoredFlagWarning() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var err error
	stdout, stderr := captureStd(s.T(), func() {
		err = newAppWithArgs([]string{"--transport", "http", "--listen", "127.0.0.1:0", "--auth-token", testToken, "--session-timeout", "1m"}, func([]string) error {
			return serveTransport(ctx, k8stools.Options{})
		})
	})
	s.Require().NoError(err)
	s.Empty(stdout)
	s.NotContains(stderr, "ignored in stdio mode")
	s.NotContains(stderr, testToken, "startup log must not reveal the token")
	s.NotContains(stdout, testToken)
}

// TestHTTPModeLogsGoToStderr covers the stderr discipline: with klog redirected
// as runK8sServer does, klog and the HTTP server's own log output reach stderr
// and nothing reaches stdout.
func (s *MainTestSuite) TestHTTPModeLogsGoToStderr() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var err error
	stdout, stderr := captureStd(s.T(), func() {
		redirectKlog(os.Stderr)
		klog.Info("klog line in http mode")
		klog.Flush()
		err = runHTTPServer(ctx, httpConfig{Listen: "127.0.0.1:0", Token: testToken, SessionTimeout: time.Minute}, k8stools.Options{})
	})
	klog.SetOutput(os.Stderr)
	s.Require().NoError(err)
	s.Empty(stdout)
	s.Contains(stderr, "klog line in http mode")
	s.Contains(stderr, "serving Streamable HTTP")
	s.Contains(stderr, "auth=true")
	s.NotContains(stderr, testToken, "startup log records only whether auth is on")
	s.NotContains(stdout, testToken)
}

var markdownLink = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// TestDocsLinksResolveAndStatus checks the updated docs: the CAPABILITIES row
// and that every relative link resolves to an existing file or directory.
func (s *MainTestSuite) TestDocsLinksResolveAndStatus() {
	root := filepath.Join("..", "..")
	capabilities, err := os.ReadFile(filepath.Join(root, "docs", "CAPABILITIES.md"))
	s.Require().NoError(err)
	s.Contains(string(capabilities), "| Kubernetes | `cmd/k8s-mcp` | stdio, Streamable HTTP | Implemented (stdio, Streamable HTTP; sanitized operation log on stdout in HTTP mode) |")
	s.NotContains(string(capabilities), "HTTP transport deferred")

	design, err := os.ReadFile(filepath.Join(root, "docs", "architecture", "k8s-mcp.md"))
	s.Require().NoError(err)
	s.Contains(string(design), "stdio and Streamable HTTP")
	for _, marker := range []string{"HTTP transport deferred", "(deferred; not implemented)", "*(deferred)* `", "*(deferred)* HTTP", "*(deferred)* Context", "*(deferred)* Share"} {
		s.NotContains(string(design), marker)
	}

	readme, err := os.ReadFile(filepath.Join(root, "cmd", "k8s-mcp", "README.md"))
	s.Require().NoError(err)
	for _, want := range []string{"--transport", "--listen", "--auth-token", "--session-timeout", "K8S_MCP_AUTH_TOKEN", "claude mcp add --transport http", "process list", "reverse proxy"} {
		s.Contains(string(readme), want)
	}

	parity, err := os.ReadFile(filepath.Join(root, "docs", "parity.md"))
	s.Require().NoError(err)
	s.Contains(string(parity), "Streamable HTTP")
	s.NotContains(string(parity), "deferred to a follow-up sprint")

	docs := []string{
		"README.md",
		"cmd/k8s-mcp/README.md",
		"docs/CAPABILITIES.md",
		"docs/parity.md",
		"docs/architecture/README.md",
		"docs/architecture/k8s-mcp.md",
	}
	for _, doc := range docs {
		data, err := os.ReadFile(filepath.Join(root, doc))
		s.Require().NoError(err, doc)
		for _, m := range markdownLink.FindAllStringSubmatch(string(data), -1) {
			target := m[1]
			if strings.Contains(target, "://") || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			target, _, _ = strings.Cut(target, "#")
			_, err := os.Stat(filepath.Join(root, filepath.Dir(doc), target))
			s.NoError(err, "%s links to missing %s", doc, m[1])
		}
	}
	_, err = os.Stat(filepath.Join(root, "docs", "architecture", "pending", "k8s-mcp.md"))
	s.True(os.IsNotExist(err), "design doc must be moved out of pending/")
}
