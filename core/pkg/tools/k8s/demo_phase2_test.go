package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

type demoPhase2Suite struct{ suite.Suite }

func TestDemoPhase2(t *testing.T) { suite.Run(t, new(demoPhase2Suite)) }

const demoSecretYAML = `
apiVersion: v1
kind: Secret
metadata:
  name: db
  namespace: prod
  managedFields: [{manager: kubectl}]
  annotations:
    kubectl.kubernetes.io/last-applied-configuration: '{"data":{"pw":"c2VjcmV0"}}'
data: {pw: c2VjcmV0}
`

// TestSecretRedaction renders a Secret at every verbosity and checks the
// payload never appears.
func (s *demoPhase2Suite) TestSecretRedaction() {
	obj := &unstructured.Unstructured{}
	s.Require().NoError(yaml.Unmarshal([]byte(demoSecretYAML), &obj.Object))

	for _, v := range []Verbosity{VerbosityMinimal, VerbosityStandard, VerbosityFull} {
		out, err := FormatObject(obj, v)
		s.Require().NoError(err)
		fmt.Printf("[%s]\n%s", v, out)
		s.NotContains(out, secretPayload)
		switch v {
		case VerbosityMinimal:
			s.NotContains(out, "\ndata:")
		case VerbosityStandard:
			s.Contains(out, "pw: "+RedactedValue)
			s.NotContains(out, "managedFields")
			s.NotContains(out, lastAppliedAnnotation)
		case VerbosityFull:
			s.Contains(out, "pw: "+RedactedValue)
			s.Contains(out, "managedFields")
			s.Contains(out, lastAppliedAnnotation+": "+RedactedValue)
		}
	}
}

// TestTableToTSV renders a fake Table through the TSV formatter.
func (s *demoPhase2Suite) TestTableToTSV() {
	for _, v := range []Verbosity{VerbosityMinimal, VerbosityStandard, VerbosityFull} {
		t, err := TableToTSV(tableFixture(), v, true)
		s.Require().NoError(err)
		out, err := t.Render()
		s.Require().NoError(err)
		fmt.Printf("table %s:\n%s", v, out)
		s.True(strings.HasPrefix(out, "NAMESPACE\t"))
	}
}

// TestAPIResources serves core, apps and a CRD group through api_resources.
func (s *demoPhase2Suite) TestAPIResources() {
	srv, err := NewServerWithCluster(newFakeCluster(newResourcesDiscovery(resourceFixture(), nil)))
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      ToolAPIResource,
		Arguments: map[string]any{"verbosity": "standard"},
	})
	s.Require().NoError(err)
	s.Require().False(res.IsError)
	out := resultText(s.T(), res, 0)
	fmt.Printf("api_resources standard:\n%s", out)
	s.Contains(out, "pods\tpo\tv1\ttrue\tPod\n")
	s.Contains(out, "widgets\twd\texample.com/v1\ttrue\tWidget\n")
	s.NotContains(out, "/log")
	s.NotContains(out, "/scale")
}
