package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type demoOperatorPhase1Suite struct{ suite.Suite }

func TestDemoOperatorPhase1(t *testing.T) { suite.Run(t, new(demoOperatorPhase1Suite)) }

// TestDescribeOrderingAndCompaction prints describe at standard for the
// 10-container Pod fixture and for the Deployment fixture whose containers
// share an image, with line counts before (untrimmed rendering) and after.
func (s *demoOperatorPhase1Suite) TestDescribeOrderingAndCompaction() {
	pod := newGetCluster(tableClient("prod", podTable7()), pod7Fixture())
	pod.core = eventsClient(nil, nil)
	podText, podLines, preLines := s.measure(pod, pod7Fixture(), "pods", "web-1")
	fmt.Printf("describe pods web-1\n%s\n", podText)
	fmt.Printf("describe pods web-1  pre-sprint standard: %d lines   standard: %d lines (< 150, <= 40%%)\n\n", preLines, podLines)
	s.True(strings.HasPrefix(podText, "summary:\n- Ready: 7/10\n"))
	s.Contains(podText, "- image: nginx:1.27\n  lastState: terminated reason=Error exitCode=1 finishedAt=2026-12-10T08:59:00Z\n  limits: cpu=500m memory=256Mi\n  name: app\n  ready: true\n  requests: cpu=100m memory=128Mi\n  restartCount: 2\n  state: running startedAt=2026-12-10T09:00:00Z\n")
	s.Contains(podText, "  name: log-shipper\n")
	s.Contains(podText, "  type: sidecar\n")

	dep := newGetCluster(tableClient("prod", deploymentTable("stargate-dev")), deployment7Fixture())
	dep.core = eventsClient(nil, nil)
	depText, depLines, depPre := s.measure(dep, deployment7Fixture(), "deployments", "stargate-dev")
	fmt.Printf("describe deployments stargate-dev\n%s\n", depText)
	fmt.Printf("describe deployments stargate-dev  pre-sprint standard: %d lines   standard: %d lines (< 80)\n", depPre, depLines)
	s.True(strings.HasPrefix(depText, "summary:"))
	s.Contains(depText, "- Images: nginx:1.27,envoy:v1.30\n")
}

// measure returns the standard describe text, its line count and the line
// count of the pre-sprint rendering.
func (s *demoOperatorPhase1Suite) measure(cluster Cluster, obj *unstructured.Unstructured, resource, name string) (text string, lines, preLines int) {
	srv, err := NewServerWithCluster(cluster)
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolDescribe, Arguments: map[string]any{
		"verbosity": "standard", "resource": resource, "name": name, "namespace": "prod",
	}})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%v", res.Content)
	text = resultText(s.T(), res, 0)
	pre, err := preSprintStandard(obj, text)
	s.Require().NoError(err)
	return text, lineCount(text), lineCount(pre)
}
