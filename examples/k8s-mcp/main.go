package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"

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

func runK8sMCPExample(args []string) error {
	kubeconfig, err := resolveKubeconfig(krait.GetString("app.kubeconfig"))
	if err != nil {
		return err
	}
	namespace := krait.GetString("app.namespace")

	ctx := context.Background()

	// Start k8s-mcp (stdio, read-only) in AI mode for JSON output.
	cmd := exec.Command("go", "run", "../../cmd/k8s-mcp/main.go", "--kubeconfig", kubeconfig, "--ai-mode")
	cmd.Stderr = os.Stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer cmd.Process.Kill()

	client := mcp.NewClient(&mcp.Implementation{Name: "example-k8s-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: stdout, Writer: stdin}, nil)
	if err != nil {
		return fmt.Errorf("connect to k8s-mcp: %w", err)
	}
	defer session.Close()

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

func main() {
	app := krait.App("example-k8s", "An example client for the k8s MCP server", "Lists contexts and pods through the read-only k8s MCP server.").
		WithString("app.kubeconfig", "Kubeconfig path (default: KUBECONFIG or ~/.kube/config)", "kubeconfig", "").
		WithString("app.namespace", "Namespace whose pods are listed", "namespace", "K8S_NAMESPACE", "default").
		WithRun(runK8sMCPExample)

	if err := app.Execute(); err != nil {
		log.Fatal(err)
	}
}
