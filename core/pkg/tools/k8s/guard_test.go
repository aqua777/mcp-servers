package k8s

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

type guardTestSuite struct {
	suite.Suite
}

func TestGuardTestSuite(t *testing.T) {
	suite.Run(t, new(guardTestSuite))
}

// stubBase counts calls and answers 200.
type stubBase struct{ calls int }

func (b *stubBase) RoundTrip(*http.Request) (*http.Response, error) {
	b.calls++
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

func (s *guardTestSuite) TestGetPassesThrough() {
	base := &stubBase{}
	req := httptest.NewRequest(http.MethodGet, "http://x/api", nil)
	resp, err := readOnlyTransport(base).RoundTrip(req)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, resp.StatusCode)
	s.Equal(1, base.calls)
}

func (s *guardTestSuite) TestNonGetRejected() {
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions} {
		base := &stubBase{}
		req := httptest.NewRequest(m, "http://x/api/v1/pods", strings.NewReader("body"))
		resp, err := readOnlyTransport(base).RoundTrip(req)
		s.Nil(resp, m)
		s.Require().Error(err, m)
		s.Contains(err.Error(), m)
		s.Contains(err.Error(), "/api/v1/pods")
		s.Zero(base.calls, m)
	}
}

func (s *guardTestSuite) TestNilBaseUsesDefaultTransport() {
	g := readOnlyTransport(nil).(*guardTransport)
	s.Same(http.DefaultTransport, g.base)
}

func (s *guardTestSuite) TestGuardInstalledOnEveryClient() {
	api := newFakeAPI(s.T())
	path := writeKubeconfig(s.T(), testKubeconfig(api.URL, "a", "a"))
	c := mustCluster(s.T(), Options{Kubeconfig: path})
	cs := c.current()
	ctx := context.Background()

	_, err := cs.typed.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	s.Require().NoError(err)
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	_, err = cs.dynamic.Resource(gvr).List(ctx, metav1.ListOptions{})
	s.Require().NoError(err)
	_, err = cs.discovery.ServerVersion()
	s.Require().NoError(err)
	before := len(api.requests())
	s.Equal(3, before)

	_, err = cs.typed.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{}, metav1.CreateOptions{})
	s.Error(err)
	ns := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "x"}}}
	_, err = cs.dynamic.Resource(gvr).Create(ctx, ns, metav1.CreateOptions{})
	s.Error(err)
	rc, ok := cs.discovery.RESTClient().(*rest.RESTClient)
	s.Require().True(ok)
	s.Error(rc.Post().AbsPath("/x").Do(ctx).Error())

	// The metrics path uses the typed client's REST client; it must be guarded too.
	s.Error(cs.typed.CoreV1().RESTClient().Post().AbsPath("/apis/metrics.k8s.io/v1beta1/nodes").Do(ctx).Error())

	httpClient, err := rest.HTTPClientFor(cs.restCfg)
	s.Require().NoError(err)
	_, err = httpClient.Post(api.URL+"/api", "text/plain", strings.NewReader("x"))
	s.Error(err)

	s.Zero(api.nonGet())
	s.Len(api.requests(), before)
}
