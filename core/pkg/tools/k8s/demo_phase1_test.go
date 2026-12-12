package k8s

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type demoPhase1Suite struct{ suite.Suite }

func TestDemoPhase1(t *testing.T) { suite.Run(t, new(demoPhase1Suite)) }

// TestServerWalkthrough resolves a kubeconfig against an httptest API server,
// builds the MCP server and calls api_versions through an MCP client.
func (s *demoPhase1Suite) TestServerWalkthrough() {
	api := newDiscoveryServer(s.T())
	path := writeFile(s.T(), "kubeconfig", kubeconfigYAML(api.URL, api.URL, "dev"))

	srv, err := NewServer(context.Background(), Options{Kubeconfig: path})
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)

	names := toolNames(s.T(), cs)
	fmt.Printf("tools: %v\n", names)
	s.ElementsMatch([]string{ToolGet, ToolDescribe, ToolExplain, ToolAPIResource, ToolAPIVersions, ToolLogs, ToolTop}, names)

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      ToolAPIVersions,
		Arguments: map[string]any{"verbosity": "standard"},
	})
	s.Require().NoError(err)
	s.Require().False(res.IsError)
	out := resultText(s.T(), res, 0)
	fmt.Print(out)
	s.Contains(out, "GROUPVERSION\tPREFERRED\nv1\ttrue\napps/v1\ttrue\n")
	s.Contains(out, "metrics.k8s.io/v1beta1\ttrue\n")
}

// TestUnknownContext shows the error for a context absent from the kubeconfig.
func (s *demoPhase1Suite) TestUnknownContext() {
	path := writeFile(s.T(), "kubeconfig", kubeconfigYAML(serverDev, serverProd, "dev"))
	_, err := NewServer(context.Background(), Options{Kubeconfig: path, Context: "nope"})
	fmt.Println(`--- context "nope" ---`)
	fmt.Printf("error: %v\n", err)
	s.ErrorIs(err, ErrContextNotFound)
}

// TestMissingKubeconfig shows the error for an unreadable kubeconfig path.
func (s *demoPhase1Suite) TestMissingKubeconfig() {
	_, err := NewServer(context.Background(), Options{Kubeconfig: filepath.Join(s.T().TempDir(), "absent")})
	fmt.Println("--- missing kubeconfig ---")
	fmt.Printf("error: %v\n", err)
	s.ErrorIs(err, ErrKubeconfig)
}
