package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/aqua777/krait"
	"github.com/aqua777/mcp-servers/common"
	"github.com/aqua777/mcp-servers/core/pkg/tools/k8s"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Flag defaults live here and nowhere else.
const (
	defaultKubeconfig = ""
	defaultContext    = ""
	defaultListen     = "127.0.0.1:8080"
)

// appConfig is the resolved CLI configuration.
type appConfig struct {
	Kubeconfig string
	Context    string
	Listen     string
	// LogOperations enables one log line per tool call.
	LogOperations bool
}

// logger carries all server output (startup, warnings, shutdown, operations),
// in one logfmt format on stdout.
var logger = k8s.NewLogger(os.Stdout)

// loadConfig reads the krait parameters of the executing command.
func loadConfig() appConfig {
	return appConfig{
		Kubeconfig:    krait.GetString("app.kubeconfig"),
		Context:       krait.GetString("app.context"),
		Listen:        krait.GetString("app.listen"),
		LogOperations: true,
	}
}

// newApp wires the krait flags and run function.
func newApp(run func(args []string) error) *krait.Command {
	return krait.App(common.MCP_K8s, "Kubernetes MCP Server", "A read-only MCP server for inspecting a Kubernetes cluster over Streamable HTTP at /mcp.").
		WithString("app.kubeconfig", "Kubeconfig file; empty uses $KUBECONFIG, then ~/.kube/config", "kubeconfig", "K8S_MCP_KUBECONFIG", defaultKubeconfig).
		WithString("app.context", "Kube context; empty uses the kubeconfig current-context", "context", "K8S_MCP_CONTEXT", defaultContext).
		WithString("app.listen", "host:port to bind; the endpoint path is /mcp", "listen", "K8S_MCP_LISTEN", defaultListen).
		WithSilenceErrors().
		WithRun(run)
}

// runK8sServer is the krait run function. It reads the configuration, builds
// the cluster once, binds the listener, and serves until the process context
// is cancelled (SIGINT/SIGTERM).
//
// Raises:
//
//	error: positional arguments supplied
//	error: k8s.NewCluster failed (wraps k8s.ErrKubeconfig or k8s.ErrContextNotFound)
//	error: listen address invalid (not host:port) or cannot be bound
//	error: HTTP serving failed for a reason other than http.ErrServerClosed
func runK8sServer(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runServer(ctx, args, loadConfig())
}

// runServer is runK8sServer with an explicit context and configuration.
func runServer(ctx context.Context, args []string, cfg appConfig) error {
	if len(args) > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", args)
	}
	cluster, err := k8s.NewCluster(k8s.Options{Kubeconfig: cfg.Kubeconfig, Context: cfg.Context})
	if err != nil {
		return fmt.Errorf("connecting to cluster configuration: %w", err)
	}
	listener, err := bindListener(cfg.Listen)
	if err != nil {
		return err
	}
	warnIfExposed(listener.Addr())
	logger.Eventf(k8s.LevelInfo, "serving MCP Streamable HTTP on http://%s%s", listener.Addr(), mcpPath)
	var oplog *k8s.OperationLog
	if cfg.LogOperations {
		oplog = k8s.NewOperationLog(logger)
	}
	return serveHTTP(ctx, listener, func() (*mcp.Server, error) {
		return k8s.NewServerWithLog(cluster, oplog)
	})
}

// warnIfExposed logs a single warning when the bound address is not loopback.
func warnIfExposed(addr net.Addr) {
	tcp, ok := addr.(*net.TCPAddr)
	if ok && tcp.IP.IsLoopback() {
		return
	}
	logger.Eventf(k8s.LevelWarn, "%s is not a loopback address; the endpoint is unauthenticated and exposes cluster read access to the network", addr)
}

func main() {
	if err := newApp(runK8sServer).Execute(); err != nil {
		logger.Eventf(k8s.LevelError, "fatal: %v", err)
		os.Exit(1)
	}
}
