package k8s

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
)

type apiResourcesSuite struct{ suite.Suite }

func TestAPIResourcesSuite(t *testing.T) { suite.Run(t, new(apiResourcesSuite)) }

func (s *apiResourcesSuite) call(d *resourcesDiscovery, in APIResourcesInput) (*mcp.CallToolResult, error) {
	h := &server{cluster: newFakeCluster(d)}
	res, _, err := h.handleAPIResources(context.Background(), nil, in)
	return res, err
}

func (s *apiResourcesSuite) text(in APIResourcesInput) string {
	res, err := s.call(newResourcesDiscovery(resourceFixture(), nil), in)
	s.Require().NoError(err)
	s.Require().Len(res.Content, 1)
	return resultText(s.T(), res, 0)
}

func (s *apiResourcesSuite) TestMinimalSortedByGroupThenName() {
	s.Equal("NAME\nnodes\npods\ndeployments\nwidgets\n", s.text(APIResourcesInput{Verbosity: "minimal"}))
}

func (s *apiResourcesSuite) TestStandardColumnsAndCRD() {
	want := strings.Join([]string{
		"NAME\tSHORTNAMES\tAPIVERSION\tNAMESPACED\tKIND",
		"nodes\tno\tv1\tfalse\tNode",
		"pods\tpo\tv1\ttrue\tPod",
		"deployments\tdeploy\tapps/v1\ttrue\tDeployment",
		"widgets\twd\texample.com/v1\ttrue\tWidget",
		"",
	}, "\n")
	s.Equal(want, s.text(APIResourcesInput{Verbosity: "standard"}))
}

func (s *apiResourcesSuite) TestFullColumns() {
	lines := strings.Split(s.text(APIResourcesInput{Verbosity: "full"}), "\n")
	s.Equal("NAME\tSHORTNAMES\tAPIVERSION\tNAMESPACED\tKIND\tVERBS\tCATEGORIES", lines[0])
	s.Equal("pods\tpo\tv1\ttrue\tPod\tget,list,delete\tall", lines[2])
}

func (s *apiResourcesSuite) TestSubresourcesExcluded() {
	s.NotContains(s.text(APIResourcesInput{Verbosity: "minimal"}), "/")
}

func (s *apiResourcesSuite) TestAPIGroupFilter() {
	s.Equal("NAME\ndeployments\n", s.text(APIResourcesInput{Verbosity: "minimal", APIGroup: "apps"}))
	s.Equal("NAME\n", s.text(APIResourcesInput{Verbosity: "minimal", APIGroup: "nope"}))
}

func (s *apiResourcesSuite) TestNamespacedFilter() {
	yes, no := true, false
	s.Equal("NAME\npods\ndeployments\nwidgets\n", s.text(APIResourcesInput{Verbosity: "minimal", Namespaced: &yes}))
	s.Equal("NAME\nnodes\n", s.text(APIResourcesInput{Verbosity: "minimal", Namespaced: &no}))
}

func (s *apiResourcesSuite) TestVerbsAreAnded() {
	s.Equal("NAME\npods\ndeployments\n", s.text(APIResourcesInput{Verbosity: "minimal", Verbs: []string{"list", "delete"}}))
	s.Equal("NAME\n", s.text(APIResourcesInput{Verbosity: "minimal", Verbs: []string{"list", "patch"}}))
}

func (s *apiResourcesSuite) TestInvalidInput() {
	d := newResourcesDiscovery(resourceFixture(), nil)
	_, err := s.call(d, APIResourcesInput{Verbosity: "loud"})
	s.ErrorIs(err, ErrInvalidVerbosity)
	_, err = s.call(d, APIResourcesInput{Verbosity: "minimal", Verbs: []string{"get", ""}})
	s.ErrorIs(err, ErrInvalidArgument)
}

func (s *apiResourcesSuite) TestPartialFailureWarns() {
	gdf := &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{
		{Group: "metrics.k8s.io", Version: "v1beta1"}: errors.New("unavailable"),
	}}
	res, err := s.call(newResourcesDiscovery(resourceFixture(), gdf), APIResourcesInput{Verbosity: "minimal"})
	s.Require().NoError(err)
	s.Require().Len(res.Content, 2)
	s.Contains(resultText(s.T(), res, 0), "pods")
	warn := resultText(s.T(), res, 1)
	s.True(strings.HasPrefix(warn, warningPrefix))
	s.Contains(warn, "metrics.k8s.io/v1beta1")
	s.Contains(warn, "unavailable")
}

func (s *apiResourcesSuite) TestTotalFailure() {
	boom := errors.New("boom")
	_, err := s.call(newResourcesDiscovery(nil, boom), APIResourcesInput{Verbosity: "minimal"})
	s.ErrorIs(err, boom)

	gdf := &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{{Version: "v1"}: boom}}
	_, err = s.call(newResourcesDiscovery(nil, gdf), APIResourcesInput{Verbosity: "minimal"})
	s.Error(err)
}

func (s *apiResourcesSuite) TestDiscoveryWarningNonGroupError() {
	s.Equal("boom", discoveryWarning(errors.New("boom")))
}

func (s *apiResourcesSuite) TestRowsSkipBadEntries() {
	lists := resourceFixture()
	lists = append(lists, nil)
	lists[0].GroupVersion = "a/b/c"
	rows := apiResourceRows(lists)
	for _, r := range rows {
		s.NotEqual("widgets", r.resource.Name)
	}
}

func (s *apiResourcesSuite) TestThroughMCP() {
	srv, err := NewServerWithCluster(newFakeCluster(newResourcesDiscovery(resourceFixture(), nil)))
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      ToolAPIResource,
		Arguments: map[string]any{"verbosity": "minimal", "apiGroup": "apps", "namespaced": true, "verbs": []string{"delete"}},
	})
	s.Require().NoError(err)
	s.False(res.IsError)
	s.Equal("NAME\ndeployments\n", resultText(s.T(), res, 0))
}
