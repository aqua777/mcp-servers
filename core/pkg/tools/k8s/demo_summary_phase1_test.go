package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type demoSummaryPhase1Suite struct{ suite.Suite }

func TestDemoSummaryPhase1(t *testing.T) { suite.Run(t, new(demoSummaryPhase1Suite)) }

// TestSummaryHeaderAndDegradation describes the 7-container Deployment at
// standard through an in-memory MCP session: once with the Table columns as
// the summary header, once with a Table client that returns
// ErrTableUnsupported, which yields no summary and a warning block.
func (s *demoSummaryPhase1Suite) TestSummaryHeaderAndDegradation() {
	args := map[string]any{"verbosity": "standard", "resource": "deployments", "name": "stargate-dev", "namespace": "prod"}

	cluster := newGetCluster(tableClient("prod", deploymentTable("stargate-dev")), deployment7Fixture())
	cluster.core = eventsClient(nil, nil)
	res := s.describe(cluster, args)
	s.Require().Len(res.Content, 1)
	out := resultText(s.T(), res, 0)
	fmt.Printf("describe deployments stargate-dev standard (summary block):\n%s\n", out[strings.Index(out, "summary:"):])
	s.Contains(out, "summary:\n- Ready: 3/3\n- Up-to-date: \"3\"\n- Available: \"3\"\n- Age: 41d\n- Containers: app,sidecar,worker\n")
	s.Contains(out, "- Images: nginx:1.27,envoy:v1.30\n")
	s.Contains(out, "- Selector: app=web\n")

	cluster = newGetCluster(&fakeTableClient{err: ErrTableUnsupported}, deployment7Fixture())
	cluster.core = eventsClient(nil, nil)
	res = s.describe(cluster, args)
	s.Require().Len(res.Content, 2)
	fmt.Printf("--- aggregated API (ErrTableUnsupported) ---\n")
	fmt.Printf("(summary key present: %t)\n%s\n", strings.Contains(resultText(s.T(), res, 0), "summary:"), resultText(s.T(), res, 1))
	s.NotContains(resultText(s.T(), res, 0), "summary:")
	s.Contains(resultText(s.T(), res, 1), "# warning: summary unavailable: ")
	s.Contains(resultText(s.T(), res, 1), "Table")
}

func (s *demoSummaryPhase1Suite) describe(cluster *fakeCluster, args map[string]any) *mcp.CallToolResult {
	srv, err := NewServerWithCluster(cluster)
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolDescribe, Arguments: args})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%v", res.Content)
	return res
}
