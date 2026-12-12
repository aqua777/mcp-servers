package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type demoOutput2Phase2Suite struct{ suite.Suite }

func TestDemoOutput2Phase2(t *testing.T) { suite.Run(t, new(demoOutput2Phase2Suite)) }

// TestDescribePodCompaction prints describe at standard of podOpsFixture and
// the line counts before and after the volume and ownerReferences compaction.
func (s *demoOutput2Phase2Suite) TestDescribePodCompaction() {
	cluster := newGetCluster(tableClient("prod", podTable7()), podOpsFixture())
	cluster.core = eventsClient(nil, nil)
	srv, err := NewServerWithCluster(cluster)
	s.Require().NoError(err)
	res, err := connectClient(s.T(), srv).CallTool(context.Background(), &mcp.CallToolParams{
		Name:      ToolDescribe,
		Arguments: map[string]any{"verbosity": "standard", "resource": "pods", "name": "web-1", "namespace": "prod"},
	})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%v", res.Content)
	text := resultText(s.T(), res, 0)

	before, err := withOriginalVolumesAndOwners(podOpsFixture(), text)
	s.Require().NoError(err)
	volumes := yamlLines(text, "volumes")
	fmt.Println("--- describe pods web-1, standard ---")
	fmt.Print(text)
	fmt.Printf("describe pods web-1  before: %d lines   after: %d lines   (after <= before - 30)\n", countLines(before), countLines(text))
	fmt.Printf("ownerReferences occurrences: %d   volumes block: %d lines\n", strings.Count(text, "ownerReferences:"), len(volumes))

	s.LessOrEqual(countLines(text), countLines(before)-30)
	s.Equal(1, strings.Count(text, "ownerReferences:"))
	s.Len(volumes, 15)
	s.Contains(text, "- kube-api-access-x7k2p (projected)\n")
	s.Contains(text, "  limits: cpu=500m ephemeral-storage=1Gi memory=2Gi\n")
	s.Contains(text, "  requests: cpu=11m ephemeral-storage=10Mi memory=22Mi\n")
}
