package k8s

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/suite"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

type tablesSuite struct {
	suite.Suite
	server  *httptest.Server
	path    string
	accept  string
	query   url.Values
	status  int
	body    any
	client  TableClient
	podsGVR schema.GroupVersionResource
}

func TestTablesSuite(t *testing.T) { suite.Run(t, new(tablesSuite)) }

func (s *tablesSuite) SetupTest() {
	s.status = http.StatusOK
	s.body = &metav1.Table{TypeMeta: metav1.TypeMeta{Kind: "Table", APIVersion: "meta.k8s.io/v1"}, ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "Name"}}}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.path, s.accept, s.query = r.URL.Path, r.Header.Get("Accept"), r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		writeJSON(w, s.body)
	}))
	s.T().Cleanup(s.server.Close)
	client, err := newTableClient(&rest.Config{Host: s.server.URL})
	s.Require().NoError(err)
	s.client = client
	s.podsGVR = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
}

func (s *tablesSuite) TestNamespacedCoreRequest() {
	table, err := s.client.List(context.Background(), s.podsGVR, "prod", metav1.ListOptions{})
	s.Require().NoError(err)
	s.Equal("Table", table.Kind)
	s.Equal("/api/v1/namespaces/prod/pods", s.path)
	s.Equal("application/json;as=Table;g=meta.k8s.io;v=v1", s.accept)
	s.Equal("Metadata", s.query.Get("includeObject"))
	s.False(s.query.Has("labelSelector"))
	s.False(s.query.Has("fieldSelector"))
	s.False(s.query.Has("limit"))
}

func (s *tablesSuite) TestClusterWideGroupedRequest() {
	_, err := s.client.List(context.Background(), schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}, "", metav1.ListOptions{})
	s.Require().NoError(err)
	s.Equal("/apis/apps/v1/deployments", s.path)
}

func (s *tablesSuite) TestQueryPassthrough() {
	_, err := s.client.List(context.Background(), s.podsGVR, "", metav1.ListOptions{
		LabelSelector: "app=web,tier!=db", FieldSelector: "status.phase=Running", Limit: 25,
	})
	s.Require().NoError(err)
	s.Equal("/api/v1/pods", s.path)
	s.Equal("app=web,tier!=db", s.query.Get("labelSelector"))
	s.Equal("status.phase=Running", s.query.Get("fieldSelector"))
	s.Equal("25", s.query.Get("limit"))
}

func (s *tablesSuite) TestNonTableBody() {
	s.body = map[string]any{"kind": "PodList", "apiVersion": "v1"}
	_, err := s.client.List(context.Background(), s.podsGVR, "prod", metav1.ListOptions{})
	s.ErrorIs(err, ErrTableUnsupported)
}

func (s *tablesSuite) TestUndecodableBody() {
	_, err := decodeTable([]byte("not json"))
	s.ErrorIs(err, ErrTableUnsupported)
}

func (s *tablesSuite) TestForbiddenWrapped() {
	s.status = http.StatusForbidden
	s.body = &metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure, Reason: metav1.StatusReasonForbidden, Code: http.StatusForbidden,
		Message: "pods is forbidden",
	}
	_, err := s.client.List(context.Background(), s.podsGVR, "prod", metav1.ListOptions{})
	s.Require().Error(err)
	s.True(apierrors.IsForbidden(err))
}

func (s *tablesSuite) TestBadConfig() {
	_, err := newTableClient(&rest.Config{Host: "://bad host"})
	s.Error(err)
}
