package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type demoPhase3Suite struct{ suite.Suite }

func TestDemoPhase3(t *testing.T) { suite.Run(t, new(demoPhase3Suite)) }

// TestGetWalkthrough runs the get tool through an in-memory MCP session over
// fake discovery, dynamic and Table clients seeded with pods web-1 (prod) and
// web-2 (dev), node n1, a Secret and a Widget CRD.
func (s *demoPhase3Suite) TestGetWalkthrough() {
	tables := &fakeTableClient{tables: map[string]*metav1.Table{
		"":     podTable([3]string{"web-2", "dev", "10.0.0.6"}, [3]string{"web-1", "prod", "10.0.0.5"}),
		"prod": podTable([3]string{"web-1", "prod", "10.0.0.5"}),
	}}
	cluster := newGetCluster(tables,
		unstructuredObject("v1", "Pod", "prod", "web-1", nil),
		unstructuredObject("v1", "Pod", "dev", "web-2", nil),
		unstructuredObject("v1", "Node", "", "n1", nil),
		unstructuredObject("v1", "Secret", "prod", "db", map[string]any{"data": map[string]any{"pw": secretPayload}}),
		unstructuredObject("example.com/v1", "Widget", "prod", "w1", nil),
	)
	srv, err := NewServerWithCluster(cluster)
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)

	s.show(cs, "get pods allNamespaces minimal", map[string]any{
		"verbosity": "minimal", "resource": "pods", "allNamespaces": true,
	}, "NAMESPACE\tNAME\ndev\tweb-2\nprod\tweb-1\n")
	s.show(cs, "get pods namespace=prod standard", map[string]any{
		"verbosity": "standard", "resource": "pods", "namespace": "prod",
	}, "NAME\tREADY\tSTATUS\tRESTARTS\tAGE\nweb-1\t1/1\tRunning\t0\t3d\n")
	s.show(cs, "get po namespace=prod full", map[string]any{
		"verbosity": "full", "resource": "po", "namespace": "prod",
	}, "NAME\tREADY\tSTATUS\tRESTARTS\tAGE\tIP\tNODE\nweb-1\t1/1\tRunning\t0\t3d\t10.0.0.5\tn1\n")
	s.show(cs, "get node name=n1 minimal", map[string]any{
		"verbosity": "minimal", "resource": "node", "name": "n1",
	}, "apiVersion: v1\nkind: Node\nmetadata:\n  name: n1\n")

	out := s.call(cs, map[string]any{"verbosity": "full", "resource": "secrets", "name": "db", "namespace": "prod"})
	fmt.Printf("get secret db full:\n%s", out)
	s.Contains(out, "pw: "+RedactedValue)
	s.NotContains(out, secretPayload)

	out = s.call(cs, map[string]any{"verbosity": "standard", "resource": "widgets", "name": "w1", "namespace": "prod"})
	fmt.Printf("get widget w1 standard:\n%s", out)
	s.Contains(out, "kind: Widget")

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      ToolGet,
		Arguments: map[string]any{"verbosity": "minimal", "resource": "pods"},
	})
	s.Require().NoError(err)
	s.Require().True(res.IsError)
	msg := resultText(s.T(), res, 0)
	fmt.Printf("get pods (no namespace): error: %s\n", msg)
	s.Contains(msg, ErrScope.Error())
	s.Contains(msg, "pods is namespaced; supply namespace or allNamespaces=true")
}

// call invokes get and returns the primary text payload.
func (s *demoPhase3Suite) call(cs *mcp.ClientSession, args map[string]any) string {
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolGet, Arguments: args})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%v", res.Content)
	return resultText(s.T(), res, 0)
}

// show invokes get, prints the labelled output and compares it to want.
func (s *demoPhase3Suite) show(cs *mcp.ClientSession, label string, args map[string]any, want string) {
	out := s.call(cs, args)
	fmt.Printf("%s:\n%s", label, out)
	s.Equal(want, out, strings.TrimSpace(label))
}
