package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/aqua777/krait"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// resolveKubeconfig returns the kubeconfig file the example will use: the
// --kubeconfig flag, else the first entry of $KUBECONFIG, else ~/.kube/config.
// It fails with a clear message when that file does not exist.
func resolveKubeconfig(flagValue string) (string, error) {
	path := flagValue
	if path == "" {
		if list := filepath.SplitList(os.Getenv("KUBECONFIG")); len(list) > 0 {
			path = list[0]
		}
	}
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cannot locate a kubeconfig: %w; pass --kubeconfig <path>", err)
		}
		path = filepath.Join(home, ".kube", "config")
	}
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("kubeconfig not found at %s (%v); pass --kubeconfig <path> or set KUBECONFIG", path, err)
	}
	return path, nil
}

// printTool calls one tool and prints the text content of its result.
func printTool(ctx context.Context, session *mcp.ClientSession, name string, args map[string]any) error {
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	fmt.Printf("--- %s ---\n", name)
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			fmt.Println(t.Text)
		}
	}
	if res.IsError {
		return fmt.Errorf("%s returned a tool error", name)
	}
	return nil
}

// Environment variables that switch the example to an already running
// k8s-mcp HTTP server.
const (
	envURL   = "K8S_MCP_URL"
	envToken = "K8S_MCP_TOKEN"
)

// connectTimeout bounds the HTTP connect so an unreachable URL fails fast.
const connectTimeout = 15 * time.Second

// bearerRoundTripper adds an Authorization: Bearer header to every request.
type bearerRoundTripper struct {
	token string
	base  http.RoundTripper
}

// RoundTrip clones the request (a RoundTripper must not modify it) and sets
// the bearer header before delegating to the base transport.
func (b bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(clone)
}

// newHTTPTransport builds a Streamable HTTP client transport for url. A
// non-empty token is sent as "Authorization: Bearer <token>" on every request.
func newHTTPTransport(url, token string) *mcp.StreamableClientTransport {
	client := &http.Client{Transport: http.DefaultTransport}
	if token != "" {
		client.Transport = bearerRoundTripper{token: token, base: http.DefaultTransport}
	}
	return &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: client, MaxRetries: -1}
}

// httpSettings reads K8S_MCP_URL and K8S_MCP_TOKEN through getenv. When no URL
// is set it returns an empty url (stdio path); a token without a URL is
// ignored and reported on warn.
func httpSettings(getenv func(string) string, warn io.Writer) (url, token string) {
	url, token = getenv(envURL), getenv(envToken)
	if url == "" {
		if token != "" {
			fmt.Fprintf(warn, "%s is set without %s; ignoring it and using the stdio path\n", envToken, envURL)
		}
		return "", ""
	}
	return url, token
}

// connectHTTP connects to a running k8s-mcp HTTP server. An unreachable or
// rejecting server yields an error that names the URL.
func connectHTTP(ctx context.Context, url, token string) (*mcp.ClientSession, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "example-k8s-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, newHTTPTransport(url, token), nil)
	if err != nil {
		return nil, fmt.Errorf("cannot connect to k8s-mcp at %s: %w (is the server running, and is %s correct?)", url, err, envToken)
	}
	return session, nil
}

// connectStdio spawns k8s-mcp (stdio, read-only) in AI mode for JSON output.
// The returned cleanup stops the child process.
func connectStdio(ctx context.Context, kubeconfig string) (*mcp.ClientSession, func(), error) {
	cmd := exec.Command("go", "run", "../../cmd/k8s-mcp", "--kubeconfig", kubeconfig, "--ai-mode")
	cmd.Stderr = os.Stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = cmd.Process.Kill() }

	client := mcp.NewClient(&mcp.Implementation{Name: "example-k8s-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: stdout, Writer: stdin}, nil)
	if err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("connect to k8s-mcp: %w", err)
	}
	return session, cleanup, nil
}

// useSession lists the tools, then the contexts and the pods of namespace.
func useSession(ctx context.Context, session *mcp.ClientSession, namespace string) error {
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		return fmt.Errorf("ListTools: %w", err)
	}
	for _, t := range tools.Tools {
		fmt.Printf("tool: %s\n", t.Name)
	}

	if err := printTool(ctx, session, "k8s_list_contexts", map[string]any{}); err != nil {
		return err
	}
	return printTool(ctx, session, "k8s_get_resources", map[string]any{"kind": "pods", "namespace": namespace})
}

func runK8sMCPExample(args []string) error {
	namespace := krait.GetString("app.namespace")
	ctx := context.Background()

	if url, token := httpSettings(os.Getenv, os.Stderr); url != "" {
		fmt.Printf("connecting to %s over Streamable HTTP\n", url)
		session, err := connectHTTP(ctx, url, token)
		if err != nil {
			return err
		}
		defer session.Close()
		return useSession(ctx, session, namespace)
	}

	kubeconfig, err := resolveKubeconfig(krait.GetString("app.kubeconfig"))
	if err != nil {
		return err
	}
	session, cleanup, err := connectStdio(ctx, kubeconfig)
	if err != nil {
		return err
	}
	defer cleanup()
	defer session.Close()
	return useSession(ctx, session, namespace)
}

func main() {
	app := krait.App("example-k8s", "An example client for the k8s MCP server", "Lists contexts and pods through the read-only k8s MCP server. Set K8S_MCP_URL (and optionally K8S_MCP_TOKEN) to use a running HTTP server instead of spawning one over stdio.").
		WithString("app.kubeconfig", "Kubeconfig path (default: KUBECONFIG or ~/.kube/config)", "kubeconfig", "").
		WithString("app.namespace", "Namespace whose pods are listed", "namespace", "K8S_NAMESPACE", "default").
		WithRun(runK8sMCPExample)

	if err := app.Execute(); err != nil {
		log.Fatal(err)
	}
}
