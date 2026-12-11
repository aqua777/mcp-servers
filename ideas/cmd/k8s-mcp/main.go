// Command k8s-mcp is a read-only Kubernetes MCP server served over stdio or
// Streamable HTTP.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aqua777/krait"
	"github.com/aqua777/mcp-servers/common"
	"github.com/aqua777/mcp-servers/core/pkg/runtime"
	k8stools "github.com/aqua777/mcp-servers/core/pkg/tools/k8s"
	"k8s.io/klog/v2"
)

// Configuration keys under which krait stores each flag.
const (
	keyKubeconfig        = "app.kubeconfig"
	keyContext           = "app.context"
	keyAllowedContexts   = "app.allowed-contexts"
	keyAllowedNamespaces = "app.allowed-namespaces"
	keyOutput            = "app.output"
	keyAIMode            = "app.ai-mode"
	keyRequestTimeout    = "app.request-timeout"
	keyDefaultTailLines  = "app.default-tail-lines"
	keyMaxLogBytes       = "app.max-log-bytes"
	keyMaxOutputBytes    = "app.max-output-bytes"
	keyTransport         = "app.transport"
	keyListen            = "app.listen"
	keyAuthToken         = "app.auth-token"
	keySessionTimeout    = "app.session-timeout"
)

// splitList flattens repeated and comma-separated values into a single list,
// trimming blanks and dropping empty entries.
func splitList(values []string) []string {
	var out []string
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// unsetValue is the flag default for numeric settings; it means "use the
// package default". Explicit values are parsed and must be positive.
const unsetValue = ""

// parsePositive parses an explicitly provided numeric setting. An unset
// (empty) value yields zero so that the package default applies.
func parsePositive(flag, raw string) (int64, error) {
	if raw == unsetValue {
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("--%s must be a positive integer, got %q", flag, raw)
	}
	if n <= 0 {
		return 0, fmt.Errorf("--%s must be positive, got %d", flag, n)
	}
	return n, nil
}

// parsePositiveDuration is parsePositive for durations such as "30s".
func parsePositiveDuration(flag, raw string) (time.Duration, error) {
	if raw == unsetValue {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("--%s must be a duration such as 30s, got %q", flag, raw)
	}
	if d <= 0 {
		return 0, fmt.Errorf("--%s must be positive, got %s", flag, d)
	}
	return d, nil
}

// optionsFromFlags builds k8s.Options from the current krait configuration and
// validates explicitly set values.
func optionsFromFlags() (k8stools.Options, error) {
	output := krait.GetString(keyOutput)
	if output != "text" && output != "json" {
		return k8stools.Options{}, fmt.Errorf("--output must be %q or %q, got %q", "text", "json", output)
	}
	timeout, err := parsePositiveDuration("request-timeout", krait.GetString(keyRequestTimeout))
	if err != nil {
		return k8stools.Options{}, err
	}
	tail, err := parsePositive("default-tail-lines", krait.GetString(keyDefaultTailLines))
	if err != nil {
		return k8stools.Options{}, err
	}
	logBytes, err := parsePositive("max-log-bytes", krait.GetString(keyMaxLogBytes))
	if err != nil {
		return k8stools.Options{}, err
	}
	outBytes, err := parsePositive("max-output-bytes", krait.GetString(keyMaxOutputBytes))
	if err != nil {
		return k8stools.Options{}, err
	}
	return k8stools.Options{
		Kubeconfig:        krait.GetString(keyKubeconfig),
		Context:           krait.GetString(keyContext),
		AllowedContexts:   splitList(krait.GetStringSlice(keyAllowedContexts)),
		AllowedNamespaces: splitList(krait.GetStringSlice(keyAllowedNamespaces)),
		OutputFormat:      output,
		AIMode:            krait.GetBool(keyAIMode),
		RequestTimeout:    timeout,
		DefaultTailLines:  tail,
		MaxLogBytes:       int(logBytes),
		MaxOutputBytes:    int(outBytes),
	}, nil
}

// redirectKlog sends all client-go (klog) output to w so that stdout carries
// only MCP frames.
func redirectKlog(w io.Writer) {
	klog.LogToStderr(false)
	klog.SetOutput(w)
}

// runK8sServer is the krait run function: it builds Options from flags,
// redirects klog to stderr and serves over the selected transport (stdio or
// Streamable HTTP) until SIGINT or SIGTERM cancels the context.
func runK8sServer(args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("unexpected positional arguments: %s", strings.Join(args, " "))
	}
	opts, err := optionsFromFlags()
	if err != nil {
		return err
	}
	redirectKlog(os.Stderr)
	defer klog.Flush()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := serveTransport(ctx, opts); err != nil {
		return fmt.Errorf("error running k8s server: %w", err)
	}
	return nil
}

// runStdio runs the registered server over stdio; a variable so tests can
// observe the stdio dispatch.
var runStdio = runtime.Run

// serveTransport runs the server over the transport selected by --transport.
func serveTransport(ctx context.Context, opts k8stools.Options) error {
	transport, err := parseTransport(krait.GetString(keyTransport))
	if err != nil {
		return err
	}
	if transport == transportHTTP {
		cfg, err := httpConfigFromFlags()
		if err != nil {
			return err
		}
		return runHTTPServer(ctx, cfg, opts)
	}
	warnIgnoredHTTPFlags(os.Stderr)
	return runStdio(ctx, common.MCP_K8s, opts)
}

// newApp declares the command line for k8s-mcp with the given run function.
func newApp(run func([]string) error) *krait.Command {
	return krait.App(common.MCP_K8s, "Kubernetes MCP Server", "A read-only MCP server (stdio or Streamable HTTP) that inspects Kubernetes clusters using the caller's kubeconfig.").
		WithString(keyKubeconfig, "Path to kubeconfig (default: KUBECONFIG or ~/.kube/config)", "kubeconfig", "").
		WithString(keyContext, "Initial kubeconfig context (default: current-context)", "context", "K8S_CONTEXT", "").
		WithStringSlice(keyAllowedContexts, "Restrict context switching to these contexts (repeatable, comma-separated)", "allowed-contexts", "K8S_ALLOWED_CONTEXTS").
		WithStringSlice(keyAllowedNamespaces, "Restrict reads to these namespaces (repeatable, comma-separated)", "allowed-namespaces", "K8S_ALLOWED_NAMESPACES").
		WithStringP(keyOutput, "Default output format: text or json", "output", "o", "K8S_OUTPUT_FORMAT", "text").
		WithBoolP(keyAIMode, "Enable AI-first mode (structured JSON errors; output is compact text in every mode)", "ai-mode", "a", "K8S_AI_MODE", false).
		WithString(keyRequestTimeout, "Timeout per API call, Go duration such as 30s or 1m (default 30s)", "request-timeout", "K8S_REQUEST_TIMEOUT").
		WithString(keyDefaultTailLines, "Log lines returned when tail_lines is omitted, positive integer (default 200)", "default-tail-lines", "").
		WithString(keyMaxLogBytes, "Log output cap, positive integer bytes (default 262144)", "max-log-bytes", "").
		WithString(keyMaxOutputBytes, "Non-log output cap, positive integer bytes (default 262144)", "max-output-bytes", "").
		WithString(keyTransport, "Transport: stdio or http", "transport", "K8S_TRANSPORT", transportStdio).
		WithString(keyListen, "HTTP bind address, HTTP mode only (default 127.0.0.1:8080); non-loopback addresses require --auth-token", "listen", "K8S_LISTEN").
		WithString(keyAuthToken, "Bearer token for HTTP mode; prefer K8S_MCP_AUTH_TOKEN, command-line values are visible in the process list", "auth-token", "K8S_MCP_AUTH_TOKEN").
		WithString(keySessionTimeout, "Idle MCP session expiry, HTTP mode only, Go duration such as 90s or 2h (default 30m)", "session-timeout", "K8S_SESSION_TIMEOUT").
		WithRun(run)
}

func main() {
	if err := newApp(runK8sServer).Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Fatal error: %v\n", err)
		os.Exit(1)
	}
}
