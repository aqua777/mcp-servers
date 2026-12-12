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

// blocks returns every content block of a successful call on the default fixture.
func (s *apiResourcesSuite) blocks(in APIResourcesInput) []string {
	return s.blocksOn(newResourcesDiscovery(resourceFixture(), nil), in)
}

// blocksOn returns every content block of a successful call on d.
func (s *apiResourcesSuite) blocksOn(d *resourcesDiscovery, in APIResourcesInput) []string {
	res, err := s.call(d, in)
	s.Require().NoError(err)
	out := make([]string, len(res.Content))
	for i := range res.Content {
		out[i] = resultText(s.T(), res, i)
	}
	return out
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
	s.Equal("NAME\n", s.blocks(APIResourcesInput{Verbosity: "minimal", APIGroup: "nope"})[0])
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

func (s *apiResourcesSuite) TestEmptyCoreGroupWarns() {
	b := s.blocks(APIResourcesInput{Verbosity: "standard", APIGroup: "core"})
	s.Require().Len(b, 2)
	s.Equal("NAME\tSHORTNAMES\tAPIVERSION\tNAMESPACED\tKIND\n", b[0])
	s.True(strings.HasPrefix(b[1], warningPrefix))
	s.Contains(b[1], "core group cannot be selected")
}

func (s *apiResourcesSuite) TestEmptyUnknownGroupWarns() {
	b := s.blocks(APIResourcesInput{Verbosity: "minimal", APIGroup: "nosuch"})
	s.Require().Len(b, 2)
	s.True(strings.HasPrefix(b[1], warningPrefix))
	s.Contains(b[1], "nosuch")
	s.NotContains(b[1], "core")
}

func (s *apiResourcesSuite) TestMatchedGroupHasNoWarning() {
	b := s.blocks(APIResourcesInput{Verbosity: "minimal", APIGroup: "apps"})
	s.Len(b, 1)
}

func (s *apiResourcesSuite) TestEmptyFiltersWithoutGroupHaveNoWarning() {
	b := s.blocks(APIResourcesInput{Verbosity: "minimal", Verbs: []string{"frobnicate"}})
	s.Equal([]string{"NAME\n"}, b)
}

func (s *apiResourcesSuite) TestDiscoveryWarningPrecedesEmptyGroupWarning() {
	gdf := &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{
		{Group: "metrics.k8s.io", Version: "v1beta1"}: errors.New("unavailable"),
	}}
	b := s.blocksOn(newResourcesDiscovery(resourceFixture(), gdf), APIResourcesInput{Verbosity: "minimal", APIGroup: "core"})
	s.Require().Len(b, 3)
	s.Contains(b[1], "discovery failed for some groups")
	s.Contains(b[2], "core group cannot be selected")
}

func (s *apiResourcesSuite) TestAPIGroupEmptyWarningValues() {
	s.Equal("", apiGroupEmptyWarning("", 0))
	s.Equal("", apiGroupEmptyWarning("apps", 2))
	apps := apiGroupEmptyWarning("apps", 0)
	s.Contains(apps, "no resource matched")
	s.NotContains(apps, "core group")
	s.Contains(apiGroupEmptyWarning("core", 0), "core group cannot be selected")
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

func (s *apiResourcesSuite) TestPropertyCases() { runPropertyCases(s.T(), apiResourcesPropertyCases()) }

// apiResourcesPropertyCases returns the behavior cases of every api_resources input property.
func apiResourcesPropertyCases() []propertyCase {
	yes, no := true, false
	rows := func(s *apiResourcesSuite, in APIResourcesInput) string {
		in.Verbosity = "minimal"
		return s.text(in)
	}
	reject := func(property, scenario string, in APIResourcesInput, want error) propertyCase {
		return rejectionCaseOf(ToolAPIResource, property, scenario, func(t *testing.T) {
			s := suiteFor(t, &apiResourcesSuite{})
			_, err := s.call(newResourcesDiscovery(resourceFixture(), nil), in)
			s.ErrorIs(err, want)
		})
	}
	return []propertyCase{
		effectCaseOf(ToolAPIResource, "verbosity", "columns per level", func(t *testing.T) {
			s := suiteFor(t, &apiResourcesSuite{})
			header := func(v string) string { return strings.SplitN(s.text(APIResourcesInput{Verbosity: v}), "\n", 2)[0] }
			s.Equal("NAME", header("minimal"))
			s.Equal("NAME\tSHORTNAMES\tAPIVERSION\tNAMESPACED\tKIND", header("standard"))
			s.Equal("NAME\tSHORTNAMES\tAPIVERSION\tNAMESPACED\tKIND\tVERBS\tCATEGORIES", header("full"))
		}),
		reject("verbosity", "unknown value", APIResourcesInput{Verbosity: "loud"}, ErrInvalidVerbosity),
		reject("verbosity", "empty value", APIResourcesInput{}, ErrInvalidVerbosity),
		effectCaseOf(ToolAPIResource, "apiGroup", "filters to the group; core is present only when omitted", func(t *testing.T) {
			s := suiteFor(t, &apiResourcesSuite{})
			s.Equal("NAME\ndeployments\n", rows(s, APIResourcesInput{APIGroup: "apps"}))
			s.NotContains(rows(s, APIResourcesInput{APIGroup: "apps"}), "pods")
			s.Contains(rows(s, APIResourcesInput{}), "pods")
		}),
		effectCaseOf(ToolAPIResource, "apiGroup", "empty group result adds a warning block (core explains itself)", func(t *testing.T) {
			s := suiteFor(t, &apiResourcesSuite{})
			core := s.blocks(APIResourcesInput{Verbosity: "minimal", APIGroup: "core"})
			s.Require().Len(core, 2)
			s.Contains(core[1], "core group cannot be selected")
			s.Len(s.blocks(APIResourcesInput{Verbosity: "minimal", APIGroup: "nosuch"}), 2)
			s.Len(s.blocks(APIResourcesInput{Verbosity: "minimal", APIGroup: "apps"}), 1)
		}),
		effectCaseOf(ToolAPIResource, "namespaced", "true, false and unset give three row sets", func(t *testing.T) {
			s := suiteFor(t, &apiResourcesSuite{})
			s.Equal("NAME\npods\ndeployments\nwidgets\n", rows(s, APIResourcesInput{Namespaced: &yes}))
			s.Equal("NAME\nnodes\n", rows(s, APIResourcesInput{Namespaced: &no}))
			s.Equal("NAME\nnodes\npods\ndeployments\nwidgets\n", rows(s, APIResourcesInput{}))
		}),
		effectCaseOf(ToolAPIResource, "verbs", "one verb and several verbs that must all be supported", func(t *testing.T) {
			s := suiteFor(t, &apiResourcesSuite{})
			s.Equal("NAME\npods\ndeployments\n", rows(s, APIResourcesInput{Verbs: []string{"delete"}}))
			s.Equal("NAME\npods\ndeployments\n", rows(s, APIResourcesInput{Verbs: []string{"list", "delete"}}))
			s.Equal("NAME\nnodes\npods\ndeployments\nwidgets\n", rows(s, APIResourcesInput{Verbs: []string{"get"}}))
			s.Equal("NAME\n", rows(s, APIResourcesInput{Verbs: []string{"list", "patch"}}))
		}),
		reject("verbs", "empty entry", APIResourcesInput{Verbosity: "minimal", Verbs: []string{"get", ""}}, ErrInvalidArgument),
	}
}
