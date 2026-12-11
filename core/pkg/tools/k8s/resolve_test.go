package k8s

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clienttesting "k8s.io/client-go/testing"
)

type resolveSuite struct{ suite.Suite }

func TestResolveSuite(t *testing.T) { suite.Run(t, new(resolveSuite)) }

func (s *resolveSuite) resolve(arg string) (Resource, error) {
	return ResolveResource(newFakeDiscovery(getResourceLists()), arg)
}

func (s *resolveSuite) TestFormsResolveToOneGVR() {
	pods := schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	for _, arg := range []string{"pods", "pod", "Pod", "PODS", "po", " po ", "pods.v1."} {
		r, err := s.resolve(arg)
		s.Require().NoError(err, arg)
		s.Equal(pods, r.GVR, arg)
		s.Equal("Pod", r.GVK.Kind, arg)
		s.True(r.Namespaced, arg)
	}
}

func (s *resolveSuite) TestGroupQualifiedAndShortName() {
	want := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	for _, arg := range []string{"deployments.apps", "deploy", "Deployment", "deployments.v1.apps"} {
		r, err := s.resolve(arg)
		s.Require().NoError(err, arg)
		s.Equal(want, r.GVR, arg)
	}
}

func (s *resolveSuite) TestCRDAndClusterScope() {
	r, err := s.resolve("widgets.v1.example.com")
	s.Require().NoError(err)
	s.Equal(schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}, r.GVR)
	s.Equal("Widget", r.GVK.Kind)

	r, err = s.resolve("no")
	s.Require().NoError(err)
	s.False(r.Namespaced)
	s.Equal("Node", r.GVK.Kind)
}

func (s *resolveSuite) TestUnknown() {
	_, err := s.resolve("gadgets")
	s.ErrorIs(err, ErrUnknownResource)
}

func (s *resolveSuite) TestCoreGroupWinsOverOtherGroups() {
	for arg, kind := range map[string]string{"events": "Event", "pods": "Pod"} {
		r, err := ResolveResource(newFakeDiscovery(metricsResourceLists()), arg)
		s.Require().NoError(err, arg)
		s.Equal("", r.GVR.Group, arg)
		s.Equal(kind, r.GVK.Kind, arg)
	}
	r, err := s.resolve("events.events.k8s.io")
	s.Require().NoError(err)
	s.Equal("events.k8s.io", r.GVR.Group)
}

func (s *resolveSuite) TestAmbiguousPluralAcrossNonCoreGroups() {
	_, err := s.resolve("gizmos")
	s.Require().ErrorIs(err, ErrAmbiguousResource)
	s.Contains(err.Error(), "gizmos.a.example.com")
	s.Contains(err.Error(), "gizmos.b.example.com")

	r, err := s.resolve("gizmos.b.example.com")
	s.Require().NoError(err)
	s.Equal("b.example.com", r.GVR.Group)
}

func (s *resolveSuite) TestInvalidArguments() {
	for _, arg := range []string{"", "   ", "pods/log"} {
		_, err := s.resolve(arg)
		s.ErrorIs(err, ErrInvalidArgument, arg)
	}
}

func (s *resolveSuite) TestPartialDiscoveryFailureTolerated() {
	d := partialDiscovery{newFakeDiscovery(getResourceLists())}
	r, err := ResolveResource(d, "pods")
	s.Require().NoError(err)
	s.Equal("pods", r.GVR.Resource)

	_, err = ResolveResource(d, "gadgets")
	s.ErrorIs(err, ErrUnknownResource)
}

func (s *resolveSuite) TestTotalDiscoveryFailureWrapped() {
	boom := errors.New("connection refused")
	d := newFakeDiscovery(getResourceLists())
	d.PrependReactor("get", "group", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, boom
	})
	_, err := ResolveResource(d, "pods")
	s.Require().ErrorIs(err, boom)
	s.NotErrorIs(err, ErrUnknownResource)
}

func (s *resolveSuite) TestCandidatesAndHints() {
	s.Len(resourceCandidates("pods"), 1)
	s.Len(resourceCandidates("widgets.v1.example.com"), 2)
	s.Equal("pods.v1.", qualifiedName(schema.GroupVersionResource{Version: "v1", Resource: "pods"}))
	s.Equal("deployments.apps", qualifiedName(schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}))
}

func (s *resolveSuite) TestValidateScope() {
	ns := Resource{GVR: schema.GroupVersionResource{Resource: "pods"}, Namespaced: true}
	cluster := Resource{GVR: schema.GroupVersionResource{Resource: "nodes"}}
	tests := []struct {
		name      string
		r         Resource
		namespace string
		all       bool
		named     bool
		want      string
		wantErr   bool
	}{
		{name: "get-one with namespace", r: ns, namespace: "prod", named: true, want: "prod"},
		{name: "get-one without namespace", r: ns, named: true, wantErr: true},
		{name: "get-one with all", r: ns, namespace: "prod", all: true, named: true, wantErr: true},
		{name: "get-one with all only", r: ns, all: true, named: true, wantErr: true},
		{name: "list with namespace", r: ns, namespace: "prod", want: "prod"},
		{name: "list all", r: ns, all: true, want: ""},
		{name: "list with neither", r: ns, wantErr: true},
		{name: "list with both", r: ns, namespace: "prod", all: true, wantErr: true},
		{name: "cluster plain", r: cluster, want: ""},
		{name: "cluster named", r: cluster, named: true, want: ""},
		{name: "cluster with namespace", r: cluster, namespace: "prod", wantErr: true},
		{name: "cluster with all", r: cluster, all: true, wantErr: true},
	}
	for _, tc := range tests {
		got, err := ValidateScope(tc.r, tc.namespace, tc.all, tc.named)
		if tc.wantErr {
			s.ErrorIs(err, ErrScope, tc.name)
			continue
		}
		s.Require().NoError(err, tc.name)
		s.Equal(tc.want, got, tc.name)
	}
}

func (s *resolveSuite) TestScopeMessageNamesResourceAndFix() {
	_, err := ValidateScope(Resource{GVR: schema.GroupVersionResource{Resource: "pods"}, Namespaced: true}, "", false, false)
	s.Require().ErrorIs(err, ErrScope)
	s.Contains(err.Error(), "pods is namespaced; supply namespace or allNamespaces=true")
}
