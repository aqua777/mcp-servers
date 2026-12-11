// Command k8s-mcp is an MCP client that calls the api_versions and get tools
// of a running k8s-mcp server over Streamable HTTP.
//
// Start the server first, e.g. `k8s-mcp --listen 127.0.0.1:8080`, then run
// `go run ./k8s-mcp --endpoint http://127.0.0.1:8080/mcp` from this directory.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const callTimeout = 30 * time.Second

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// run parses the flags and performs the walkthrough.
func run(args []string) error {
	fs := flag.NewFlagSet("k8s-mcp-example", flag.ContinueOnError)
	endpoint := fs.String("endpoint", "http://127.0.0.1:8080/mcp", "Streamable HTTP endpoint of a running k8s-mcp server")
	resource := fs.String("resource", "namespaces", "resource listed with the get tool")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "k8s-example-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: *endpoint}, nil)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", *endpoint, err)
	}
	defer session.Close()

	calls := []struct {
		tool string
		args map[string]any
	}{
		{"api_versions", map[string]any{"verbosity": "minimal"}},
		{"get", map[string]any{"verbosity": "standard", "resource": *resource}},
	}
	for _, c := range calls {
		out, err := callTool(ctx, session, c.tool, c.args)
		if err != nil {
			return err
		}
		fmt.Printf("== %s ==\n%s\n", c.tool, out)
	}
	return nil
}

// callTool invokes a tool and returns the text of its content blocks.
func callTool(ctx context.Context, session *mcp.ClientSession, tool string, args map[string]any) (string, error) {
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return "", fmt.Errorf("calling %s: %w", tool, err)
	}
	var blocks []string
	for _, c := range res.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			blocks = append(blocks, text.Text)
		}
	}
	out := strings.Join(blocks, "\n")
	if res.IsError {
		return "", fmt.Errorf("%s failed: %s", tool, out)
	}
	return out, nil
}
