package k8s

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
)

type demoPhase4Suite struct{ suite.Suite }

func TestDemoPhase4(t *testing.T) { suite.Run(t, new(demoPhase4Suite)) }

// TestDescribeExplainWalkthrough runs describe and explain through an
// in-memory MCP session over fakes seeded with pod web-1 (prod, owned by
// ReplicaSet web-abc, container app restarted twice, two events), a Secret and
// the Deployment OpenAPI document.
func (s *demoPhase4Suite) TestDescribeExplainWalkthrough() {
	cluster := newGetCluster(tableClient("prod", podTable([3]string{"web-1", "prod", "10.0.0.1"})),
		podFixture(),
		unstructuredObject("v1", "Secret", "prod", "db", map[string]any{"data": map[string]any{"pw": secretPayload}}),
	)
	cluster.core = eventsClient([]corev1.Event{
		event("prod", "e1", "Pod", "web-1", "uid-web-1", describeBase),
		event("prod", "e2", "Pod", "web-1", "uid-web-1", describeBase.Add(time.Minute)),
		event("prod", "unrelated", "Pod", "web-2", "uid-web-2", describeBase),
	}, nil)
	cluster.openapi = newOpenAPI(map[string]string{"apis/apps/v1": deploymentDoc})
	srv, err := NewServerWithCluster(cluster)
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)

	out := s.call(cs, ToolDescribe, map[string]any{"verbosity": "standard", "resource": "pods", "name": "web-1", "namespace": "prod"}, false)
	fmt.Printf("describe pod web-1:\n%s\n", out)
	s.Contains(out, "ownerReferences:")
	s.Contains(out, "restartCount: 2")
	s.Contains(out, "state: running startedAt=t")
	s.Contains(out, "reason: BackOff")
	s.NotContains(out, "unrelated")

	out = s.call(cs, ToolDescribe, map[string]any{"verbosity": "full", "resource": "secrets", "name": "db", "namespace": "prod"}, false)
	fmt.Printf("describe secret db full:\n%s\n", out)
	s.Contains(out, "pw: "+RedactedValue)
	s.NotContains(out, secretPayload)

	out = s.call(cs, ToolExplain, map[string]any{"verbosity": "minimal", "resource": "deployments", "fieldPath": "spec.strategy"}, false)
	fmt.Printf("explain deployments fieldPath=spec.strategy minimal:\n%s\n", out)
	s.Contains(out, "rollingUpdate: object")

	out = s.call(cs, ToolExplain, map[string]any{"verbosity": "minimal", "resource": "deployments", "fieldPath": "spec.nope"}, true)
	fmt.Printf("explain deployments fieldPath=spec.nope: error: %s\n", out)
	s.Contains(out, ErrFieldNotFound.Error())
	s.Contains(out, "available fields: replicas, selector, strategy, template")
}

// call invokes a tool and returns its primary text; wantErr states whether the
// call must be a tool error.
func (s *demoPhase4Suite) call(cs *mcp.ClientSession, tool string, args map[string]any, wantErr bool) string {
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	s.Require().NoError(err)
	s.Require().Equal(wantErr, res.IsError, "%v", res.Content)
	return resultText(s.T(), res, 0)
}
