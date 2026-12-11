package k8s

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

type demoSummaryPhase3Suite struct{ suite.Suite }

func TestDemoSummaryPhase3(t *testing.T) { suite.Run(t, new(demoSummaryPhase3Suite)) }

// TestDescribeSizes drives describe through the Streamable HTTP server and
// prints the line counts of full, the pre-sprint standard rendering and the
// new standard for the 7-container Deployment and the Pod fixture.
func (s *demoSummaryPhase3Suite) TestDescribeSizes() {
	cluster := newGetCluster(tableClient("prod", deploymentTable("stargate-dev")), deployment7Fixture())
	cluster.core = eventsClient(nil, nil)
	cs := s.connectHTTP(cluster)

	desc := s.describeTool(cs)
	fmt.Printf("describe tool description:\n%s\n\n", desc)
	s.Contains(desc, "summary")
	s.Contains(desc, "complete object")

	deployLines := s.measure(cs, deployment7Fixture(), "deployments", "stargate-dev")
	s.Less(deployLines, 80)

	cluster = newGetCluster(tableClient("prod", podTable([3]string{"web-1", "prod", "10.0.0.1"})), podFixture())
	cluster.core = eventsClient(nil, nil)
	s.measure(s.connectHTTP(cluster), podFixture(), "pods", "web-1")
}

// measure prints one table row and returns the line count of the new standard
// rendering. It asserts that standard is shorter than the pre-sprint one.
func (s *demoSummaryPhase3Suite) measure(cs *mcp.ClientSession, obj *unstructured.Unstructured, resource, name string) int {
	full := s.describe(cs, resource, name, "full")
	standard := s.describe(cs, resource, name, "standard")
	pre := s.preSprintStandard(obj, standard)
	fmt.Printf("describe %-10s %-14s full: %d lines   pre-sprint standard: %d lines   standard: %d lines\n",
		resource, name, lineCount(full), lineCount(pre), lineCount(standard))
	s.Less(lineCount(standard), lineCount(pre))
	return lineCount(standard)
}

// preSprintStandard rebuilds the pre-sprint standard document: the new
// document with its object replaced by the untrimmed FormatObject rendering
// and without the summary.
func (s *demoSummaryPhase3Suite) preSprintStandard(obj *unstructured.Unstructured, standard string) string {
	var doc map[string]any
	s.Require().NoError(yaml.Unmarshal([]byte(standard), &doc))
	object, err := FormatObject(obj, VerbosityStandard)
	s.Require().NoError(err)
	var untrimmed map[string]any
	s.Require().NoError(yaml.Unmarshal([]byte(object), &untrimmed))
	doc["object"] = untrimmed
	delete(doc, "summary")
	out, err := FormatValue(doc)
	s.Require().NoError(err)
	return out
}

func (s *demoSummaryPhase3Suite) describe(cs *mcp.ClientSession, resource, name, verbosity string) string {
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolDescribe, Arguments: map[string]any{
		"verbosity": verbosity, "resource": resource, "name": name, "namespace": "prod",
	}})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%v", res.Content)
	return resultText(s.T(), res, 0)
}

func (s *demoSummaryPhase3Suite) describeTool(cs *mcp.ClientSession) string {
	res, err := cs.ListTools(context.Background(), nil)
	s.Require().NoError(err)
	for _, tool := range res.Tools {
		if tool.Name == ToolDescribe {
			return tool.Description
		}
	}
	s.FailNow("describe tool not listed")
	return ""
}

func (s *demoSummaryPhase3Suite) connectHTTP(cluster Cluster) *mcp.ClientSession {
	srv, err := NewServerWithCluster(cluster)
	s.Require().NoError(err)
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	s.T().Cleanup(ts.Close)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "demo", Version: "0"}, nil).
		Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: ts.URL}, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = cs.Close() })
	return cs
}

func lineCount(text string) int { return strings.Count(text, "\n") }
