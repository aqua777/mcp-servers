package k8s

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type kindsTestSuite struct {
	suite.Suite
}

func TestKindsTestSuite(t *testing.T) {
	suite.Run(t, new(kindsTestSuite))
}

func (s *kindsTestSuite) TestResolveKind() {
	c, _ := newRoutedCluster(s.T(), Options{}, nil)
	cases := []struct{ kind, group, name string }{
		{"pods", "", "pods"},
		{"pod", "", "pods"},
		{"po", "", "pods"},
		{"Pod", "", "pods"},
		{"deploy", "apps", "deployments"},
		{"deployments.apps", "apps", "deployments"},
		{"events.events.k8s.io", "events.k8s.io", "events"},
		{"widgets", "example.com", "widgets"},
		{"Widget", "example.com", "widgets"},
		{"wd", "example.com", "widgets"},
		{"events.core", "", "events"},
	}
	for _, tc := range cases {
		got, err := c.ResolveKind(context.Background(), tc.kind)
		s.Require().NoError(err, tc.kind)
		s.Equal(tc.group, got.Group, tc.kind)
		s.Equal(tc.name, got.Name, tc.kind)
	}
}

func (s *kindsTestSuite) TestResolveKindPodsIgnoresMetricsGroup() {
	c, _ := newRoutedCluster(s.T(), Options{}, nil)
	got, err := c.ResolveKind(context.Background(), "pods")
	s.Require().NoError(err)
	s.Equal("", got.Group)
	got, err = c.ResolveKind(context.Background(), "pods.metrics.k8s.io")
	s.Require().NoError(err)
	s.Equal("PodMetrics", got.Kind)
}

func (s *kindsTestSuite) TestResolveKindAmbiguousListsCandidates() {
	c, _ := newRoutedCluster(s.T(), Options{}, nil)
	_, err := c.ResolveKind(context.Background(), "events")
	s.Require().Error(err)
	s.Contains(err.Error(), "ambiguous")
	s.Contains(err.Error(), "events (v1)")
	s.Contains(err.Error(), "events.events.k8s.io (events.k8s.io/v1)")
	s.Contains(err.Error(), "qualify")
}

func (s *kindsTestSuite) TestResolveKindUnknown() {
	c, _ := newRoutedCluster(s.T(), Options{}, nil)
	_, err := c.ResolveKind(context.Background(), "gadgets")
	s.Require().Error(err)
	s.Contains(err.Error(), "k8s_api_resources")
}

func (s *kindsTestSuite) TestResolveKindRefusesSecretsWithoutRequests() {
	c, api := newRoutedCluster(s.T(), Options{}, nil)
	for _, kind := range []string{"secrets", "secret", "Secret", " SECRETS "} {
		_, err := c.ResolveKind(context.Background(), kind)
		s.ErrorIs(err, ErrSecretsRefused, kind)
	}
	s.Empty(api.requests())
}

func (s *kindsTestSuite) TestSelectKindRefusesResolvedSecrets() {
	_, err := selectKind("x", []APIResource{{Name: "secrets", Kind: "Secret"}})
	s.ErrorIs(err, ErrSecretsRefused)
}

func (s *kindsTestSuite) TestDiscoveryIsCached() {
	c, api := newRoutedCluster(s.T(), Options{}, nil)
	for range 3 {
		_, err := c.APIResources(context.Background(), APIResourceFilter{})
		s.Require().NoError(err)
	}
	_, err := c.ResolveKind(context.Background(), "pods")
	s.Require().NoError(err)
	s.Len(api.requestsTo("/api"), 1)
	s.Len(api.requestsTo("/apis"), 1)
}

func (s *kindsTestSuite) TestDiscoveryRebuiltAfterUseContext() {
	c, api := newRoutedCluster(s.T(), Options{}, nil)
	_, err := c.APIResources(context.Background(), APIResourceFilter{})
	s.Require().NoError(err)
	_, err = c.UseContext(context.Background(), "b")
	s.Require().NoError(err)
	_, err = c.APIResources(context.Background(), APIResourceFilter{})
	s.Require().NoError(err)
	s.Len(api.requestsTo("/api"), 2)
}

func (s *kindsTestSuite) TestPartialDiscoveryReturnsResultsAndError() {
	c, api := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		"/apis/apps/v1": {Status: 500, Body: statusBody(500, "InternalError", "boom")},
	})
	got, err := c.APIResources(context.Background(), APIResourceFilter{})
	s.Require().ErrorIs(err, ErrPartialDiscovery)
	s.NotEmpty(got)
	for _, r := range got {
		s.NotEqual("apps", r.Group)
	}
	pods, err := c.ResolveKind(context.Background(), "pods")
	s.Require().NoError(err)
	s.Equal("pods", pods.Name)
	_, err = c.ResolveKind(context.Background(), "deployments")
	s.Require().Error(err)
	s.Contains(err.Error(), "partial")
	s.Greater(len(api.requestsTo("/api")), 1, "partial results are not cached")
}

func (s *kindsTestSuite) TestDiscoveryFailureIsAPIError() {
	c, _ := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		"/api":  {Status: 403, Body: statusBody(403, "Forbidden", "no")},
		"/apis": {Status: 403, Body: statusBody(403, "Forbidden", "no")},
	})
	_, err := c.APIResources(context.Background(), APIResourceFilter{})
	s.Require().Error(err)
	s.False(errors.Is(err, ErrPartialDiscovery))
	var apiErr *APIError
	s.Require().ErrorAs(err, &apiErr)
	s.Equal("Forbidden", apiErr.Reason)
	_, err = c.ResolveKind(context.Background(), "pods")
	s.Require().Error(err)
}

func (s *kindsTestSuite) TestAPIResourcesCancelledContext() {
	c, api := newRoutedCluster(s.T(), Options{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.APIResources(ctx, APIResourceFilter{})
	s.ErrorIs(err, context.Canceled)
	s.Empty(api.requests())
}

func (s *kindsTestSuite) TestFilterResources() {
	all := []APIResource{
		{Group: "", Name: "pods", Namespaced: true},
		{Group: "", Name: "nodes"},
		{Group: "apps", Name: "deployments", Namespaced: true},
	}
	yes, no := true, false
	s.Len(filterResources(all, APIResourceFilter{}), 3)
	s.Len(filterResources(all, APIResourceFilter{Group: "core"}), 2)
	s.Len(filterResources(all, APIResourceFilter{Group: "apps"}), 1)
	s.Len(filterResources(all, APIResourceFilter{Namespaced: &yes}), 2)
	s.Len(filterResources(all, APIResourceFilter{Namespaced: &no}), 1)
	s.Len(filterResources(all, APIResourceFilter{Group: "core", Namespaced: &no}), 1)
	s.Empty(filterResources(all, APIResourceFilter{Group: "nope"}))
}

func (s *kindsTestSuite) TestFlattenResourceLists() {
	lists := []*metav1.APIResourceList{
		nil,
		{GroupVersion: "bad/version/x"},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments", Kind: "Deployment"},
			{Name: "deployments/scale", Kind: "Scale"},
		}},
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "pods", Kind: "Pod", Group: "override", Version: "v9"},
		}},
	}
	got := flattenResourceLists(lists)
	s.Require().Len(got, 2)
	s.Equal("apps", got[0].Group)
	s.Equal("deployments", got[0].Name)
	s.Equal("override", got[1].Group)
	s.Equal("v9", got[1].Version)
	s.Empty(flattenResourceLists(nil))
}

func (s *kindsTestSuite) TestEmptyDiscoveryYieldsEmptyList() {
	c, _ := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		"/api":  {Body: `{"kind":"APIVersions","versions":[]}`},
		"/apis": {Body: `{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`},
	})
	got, err := c.APIResources(context.Background(), APIResourceFilter{})
	s.Require().NoError(err)
	s.NotNil(got)
	s.Empty(got)
}

func (s *kindsTestSuite) TestRenderAPIResourcesGrouped() {
	got := renderAPIResources([]APIResource{
		{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true, ShortNames: []string{"deploy"}},
		{Group: "apps", Version: "v1", Name: "statefulsets", Kind: "StatefulSet", Namespaced: true, ShortNames: []string{"sts", "ss"}},
		{Group: "", Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true, ShortNames: []string{"po"}},
		{Group: "", Version: "v1", Name: "nodes", Kind: "Node", ShortNames: []string{"no"}},
		{Group: "", Version: "v1", Name: "bindings", Kind: "Binding", Namespaced: true},
		{Group: "admissionregistration.k8s.io", Version: "v1", Name: "mutatingwebhookconfigurations", Kind: "M"},
		{Group: "apps", Version: "v1", Name: "x", Kind: "X"},
	})
	s.Equal(`v1 cluster: nodes (no)
v1 namespaced: pods (po), bindings
admissionregistration.k8s.io/v1 cluster: mutatingwebhookconfigurations
apps/v1 cluster: x
apps/v1 namespaced: deployments (deploy), statefulsets (sts,ss)`, got)
	s.NotContains(got, "Deployment")
	s.Equal("no resources", renderAPIResources(nil))
}

func (s *kindsTestSuite) TestReadable() {
	s.True(APIResource{Verbs: []string{"create", "get"}}.Readable())
	s.True(APIResource{Verbs: []string{"list"}}.Readable())
	s.False(APIResource{Verbs: []string{"create"}}.Readable())
	s.False(APIResource{}.Readable())
}

// kindsOf builds n readable synthetic kinds in one group.
func kindsOf(group string, n int) []APIResource {
	var rs []APIResource
	for i := 0; i < n; i++ {
		rs = append(rs, APIResource{Group: group, Version: "v1", Name: fmt.Sprintf("kind%ds", i), Namespaced: true, Verbs: []string{"get", "list"}})
	}
	return rs
}

func (s *kindsTestSuite) TestOverviewHidesUnreadable() {
	rs := []APIResource{
		{Group: "", Version: "v1", Name: "pods", Namespaced: true, ShortNames: []string{"po"}, Verbs: []string{"get", "list"}},
		{Group: "authentication.k8s.io", Version: "v1", Name: "tokenreviews", Verbs: []string{"create"}},
		{Group: "", Version: "v1", Name: "bindings", Namespaced: true},
	}
	got := renderAPIResourcesOverview(rs)
	s.Equal("v1 namespaced: pods (po)\n2 unreadable kinds hidden (no get/list); api_group or name_contains lists them", got)
	s.NotContains(got, "tokenreviews")
	s.Equal("v1 namespaced: pods (po)", renderAPIResourcesOverview(rs[:1]))
	s.Equal("no resources", renderAPIResourcesOverview(nil))
}

func (s *kindsTestSuite) TestOverviewCollapsesLargeLines() {
	eight := renderAPIResourcesOverview(kindsOf("g.io", collapseThreshold))
	s.Contains(eight, "kind7s")
	s.NotContains(eight, "kinds;")
	nine := renderAPIResourcesOverview(kindsOf("g.io", collapseThreshold+1))
	s.Equal("g.io/v1 namespaced: 9 kinds; api_group=g.io lists them", nine)
}

func (s *kindsTestSuite) TestOverviewNeverCollapsesCoreGroup() {
	rs := append(kindsOf("", 9), kindsOf("g.io", 9)...)
	got := renderAPIResourcesOverview(rs)
	s.Contains(got, "v1 namespaced: kind0s, ")
	s.Contains(got, "kind8s")
	s.NotContains(got, "api_group=core")
	s.Contains(got, "g.io/v1 namespaced: 9 kinds; api_group=g.io lists them")
}

func (s *kindsTestSuite) TestOverviewSingularUnreadable() {
	rs := append(kindsOf("", 1), APIResource{Group: "x.io", Version: "v1", Name: "r", Verbs: []string{"create"}})
	s.Contains(renderAPIResourcesOverview(rs), "1 unreadable kind hidden")
}

func (s *kindsTestSuite) TestOverviewSmallerThanFullListing() {
	rs := append(kindsOf("a.io", 20), kindsOf("b.io", 3)...)
	rs = append(rs, APIResource{Group: "c.io", Version: "v1", Name: "reviews", Verbs: []string{"create"}})
	s.Less(len(renderAPIResourcesOverview(rs)), len(renderAPIResources(rs)))
}

func (s *kindsTestSuite) TestRenderAPIResourcesForPicksListing() {
	rs := append(kindsOf("a.io", 9), APIResource{Group: "a.io", Version: "v1", Name: "reviews", Namespaced: true, Verbs: []string{"create"}})
	s.Contains(renderAPIResourcesFor(rs, apiResourcesArgs{}), "9 kinds")
	for _, args := range []apiResourcesArgs{{APIGroup: "a.io"}, {NameContains: "kind"}} {
		got := renderAPIResourcesFor(rs, args)
		s.Contains(got, "reviews")
		s.Contains(got, "kind8s")
		s.NotContains(got, "unreadable")
	}
}

func (s *kindsTestSuite) TestGroupAPIResourcesOrdersVersions() {
	groups := groupAPIResources([]APIResource{
		{Group: "g", Version: "v2", Name: "b"},
		{Group: "g", Version: "v1", Name: "a"},
	})
	s.Require().Len(groups, 2)
	s.Equal("v1", groups[0].version)
}

func (s *kindsTestSuite) TestAPIResourcesTextSmallerThanTable() {
	var rs []APIResource
	for _, g := range []string{"apps", "batch", "networking.k8s.io", "rbac.authorization.k8s.io"} {
		for _, n := range []string{"alphas", "betas", "gammas", "deltas", "epsilons", "zetas"} {
			rs = append(rs, APIResource{Group: g, Version: "v1", Name: n, Kind: "Kind" + n, Namespaced: true, ShortNames: []string{n[:2]}})
		}
	}
	rows := [][]string{{"NAME", "SHORTNAMES", "APIVERSION", "NAMESPACED", "KIND"}}
	for _, r := range rs {
		rows = append(rows, []string{r.Name, strings.Join(r.ShortNames, ","), r.Group + "/" + r.Version, "true", r.Kind})
	}
	old := len(tsvRows(rows))
	s.LessOrEqual(len(renderAPIResources(rs))*100, old*60)
}

func (s *kindsTestSuite) TestDiscoveryReportSuppressesRepeatedFailure() {
	c := newDiscoveryCache(nil)
	partial := &partialDiscoveryError{groupVersions: []string{"apps/v1"}}
	other := &partialDiscoveryError{groupVersions: []string{"batch/v1"}}
	s.Require().ErrorIs(c.report(partial), ErrPartialDiscovery)
	s.NoError(c.report(partial))
	s.Require().ErrorIs(c.report(other), ErrPartialDiscovery)
	s.NoError(c.report(nil))
	s.Require().ErrorIs(c.report(partial), ErrPartialDiscovery)
	plain := errors.New("boom")
	s.Equal(plain, c.report(plain))
	s.Equal(plain, c.report(plain))
}

func (s *kindsTestSuite) TestPartialDiscoveryWarningOnceButResolveKeepsHint() {
	c, _ := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		"/apis/apps/v1": {Status: 500, Body: statusBody(500, "InternalError", "boom")},
	})
	_, err := c.APIResources(context.Background(), APIResourceFilter{})
	s.Require().ErrorIs(err, ErrPartialDiscovery)
	s.Equal("discovery incomplete: apps/v1", partialWarning(err))
	got, err := c.APIResources(context.Background(), APIResourceFilter{})
	s.NoError(err)
	s.NotEmpty(got)
	_, err = c.ResolveKind(context.Background(), "deployments")
	s.Require().Error(err)
	s.Contains(err.Error(), "partial")
	s.Equal("", partialWarning(errors.New("x")))
}
