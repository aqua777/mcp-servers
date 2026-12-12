package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type demoSummaryPhase2Suite struct{ suite.Suite }

func TestDemoSummaryPhase2(t *testing.T) { suite.Run(t, new(demoSummaryPhase2Suite)) }

// TestTrimmedDeploymentAndSecret describes the 7-container Deployment and a
// Secret at standard through an in-memory MCP session and prints the trimmed
// output.
func (s *demoSummaryPhase2Suite) TestTrimmedDeploymentAndSecret() {
	cluster := newGetCluster(tableClient("prod", deploymentTable("stargate-dev")), deployment7Fixture())
	cluster.core = eventsClient(nil, nil)
	out := s.describe(cluster, map[string]any{"resource": "deployments", "name": "stargate-dev", "namespace": "prod"})
	lines := strings.Count(out, "\n")
	fmt.Printf("describe deployments stargate-dev standard:\n%s", out[strings.Index(out, "object:"):])
	fmt.Printf("lines: %d (< 80)\n", lines)
	s.Less(lines, 80)
	s.Contains(out, "containers: <7 items>")
	s.Contains(out, "volumes: <8 items>")
	s.NotContains(out, "annotations")

	secret := unstructuredObject("v1", "Secret", "prod", "db", map[string]any{
		"data": map[string]any{"pw": secretPayload},
		"metadata": map[string]any{"name": "db", "namespace": "prod", "annotations": map[string]any{
			lastAppliedAnnotation: secretPayload,
		}},
	})
	cluster = newGetCluster(tableClient("prod", genericTable("db")), secret)
	cluster.core = eventsClient(nil, nil)
	out = s.describe(cluster, map[string]any{"resource": "secrets", "name": "db", "namespace": "prod"})
	fmt.Printf("--- describe secrets db standard ---\n%s", out)
	s.Contains(out, "pw: <redacted>")
	s.NotContains(out, "annotations")
	s.NotContains(out, secretPayload)
}

func (s *demoSummaryPhase2Suite) describe(cluster *fakeCluster, args map[string]any) string {
	args["verbosity"] = "standard"
	srv, err := NewServerWithCluster(cluster)
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolDescribe, Arguments: args})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%v", res.Content)
	return resultText(s.T(), res, 0)
}
