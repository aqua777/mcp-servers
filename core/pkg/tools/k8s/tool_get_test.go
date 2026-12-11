package k8s

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type getSuite struct{ suite.Suite }

func TestGetSuite(t *testing.T) { suite.Run(t, new(getSuite)) }

func (s *getSuite) call(c *fakeCluster, in GetInput) (*mcp.CallToolResult, error) {
	h := &server{cluster: c}
	res, _, err := h.handleGet(context.Background(), nil, in)
	return res, err
}

func (s *getSuite) text(c *fakeCluster, in GetInput) string {
	res, err := s.call(c, in)
	s.Require().NoError(err)
	return resultText(s.T(), res, 0)
}

// podTables serves a cluster-wide table and a prod-only table.
func podTables() *fakeTableClient {
	return &fakeTableClient{tables: map[string]*metav1.Table{
		"":     podTable([3]string{"web-2", "dev", "10.0.0.6"}, [3]string{"web-1", "prod", "10.0.0.5"}),
		"prod": podTable([3]string{"web-1", "prod", "10.0.0.5"}),
	}}
}

func (s *getSuite) TestListVerbosities() {
	c := newGetCluster(podTables())
	s.Equal("NAME\nweb-1\n", s.text(c, GetInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"}))
	s.Equal("NAME\tREADY\tSTATUS\tRESTARTS\tAGE\nweb-1\t1/1\tRunning\t0\t3d\n",
		s.text(c, GetInput{Verbosity: "standard", Resource: "pods", Namespace: "prod"}))
	s.Equal("NAME\tREADY\tSTATUS\tRESTARTS\tAGE\tIP\tNODE\nweb-1\t1/1\tRunning\t0\t3d\t10.0.0.5\tn1\n",
		s.text(c, GetInput{Verbosity: "full", Resource: "po", Namespace: "prod"}))
}

func (s *getSuite) TestAllNamespacesAddsNamespaceColumn() {
	c := newGetCluster(podTables())
	out := s.text(c, GetInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true})
	s.Equal("NAMESPACE\tNAME\ndev\tweb-2\nprod\tweb-1\n", out)
	s.Equal("", c.tables.(*fakeTableClient).calls[0].namespace)
}

func (s *getSuite) TestSelectorsAndLimitForwarded() {
	tc := podTables()
	c := newGetCluster(tc)
	s.text(c, GetInput{
		Verbosity: "minimal", Resource: "pods", Namespace: "prod",
		LabelSelector: "app=web", FieldSelector: "status.phase=Running", Limit: 5,
	})
	s.Require().Len(tc.calls, 1)
	call := tc.calls[0]
	s.Equal(schema.GroupVersionResource{Version: "v1", Resource: "pods"}, call.gvr)
	s.Equal("prod", call.namespace)
	s.Equal(metav1.ListOptions{LabelSelector: "app=web", FieldSelector: "status.phase=Running", Limit: 5}, call.opts)
}

func (s *getSuite) TestEmptyListIsHeaderOnly() {
	tc := &fakeTableClient{tables: map[string]*metav1.Table{"prod": podTable()}}
	s.Equal("NAME\n", s.text(newGetCluster(tc), GetInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"}))
}

func (s *getSuite) TestRowCapWarns() {
	var rows [][3]string
	for i := 0; i < MaxListRows+1; i++ {
		rows = append(rows, [3]string{fmt.Sprintf("p%d", i), "prod", ""})
	}
	c := newGetCluster(&fakeTableClient{tables: map[string]*metav1.Table{"prod": podTable(rows...)}})
	res, err := s.call(c, GetInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"})
	s.Require().NoError(err)
	s.Require().Len(res.Content, 2)
	s.Equal(MaxListRows+1, strings.Count(resultText(s.T(), res, 0), "\n"))
	s.Contains(resultText(s.T(), res, 1), "# warning: truncated: returned 1000 rows")
}

func (s *getSuite) TestContinueTokenWarns() {
	table := podTable([3]string{"web-1", "prod", ""})
	table.Continue = "abc"
	c := newGetCluster(&fakeTableClient{tables: map[string]*metav1.Table{"prod": table}})
	res, err := s.call(c, GetInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"})
	s.Require().NoError(err)
	s.Require().Len(res.Content, 2)
	s.Contains(resultText(s.T(), res, 1), "more rows exist")
}

func (s *getSuite) TestTruncateTableWithinLimits() {
	table := podTable([3]string{"web-1", "prod", ""})
	s.Empty(truncateTable(table))
	s.Len(table.Rows, 1)
}

func (s *getSuite) TestListErrors() {
	c := newGetCluster(podTables())
	cases := map[string]struct {
		in   GetInput
		want error
	}{
		"limit too large":       {GetInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Limit: MaxListRows + 1}, ErrInvalidArgument},
		"limit negative":        {GetInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Limit: -1}, ErrInvalidArgument},
		"cluster-scoped ns":     {GetInput{Verbosity: "minimal", Resource: "nodes", Namespace: "prod"}, ErrScope},
		"no namespace":          {GetInput{Verbosity: "minimal", Resource: "pods"}, ErrScope},
		"bad verbosity":         {GetInput{Verbosity: "loud", Resource: "pods", Namespace: "prod"}, ErrInvalidVerbosity},
		"missing resource":      {GetInput{Verbosity: "minimal", Namespace: "prod"}, ErrInvalidArgument},
		"unknown resource":      {GetInput{Verbosity: "minimal", Resource: "gadgets", Namespace: "prod"}, ErrUnknownResource},
		"ambiguous resource":    {GetInput{Verbosity: "minimal", Resource: "gizmos", Namespace: "prod"}, ErrAmbiguousResource},
		"name with label":       {GetInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Name: "x", LabelSelector: "a=b"}, ErrInvalidArgument},
		"name with field":       {GetInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Name: "x", FieldSelector: "a=b"}, ErrInvalidArgument},
		"name with limit":       {GetInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Name: "x", Limit: 5}, ErrInvalidArgument},
		"name with allNs":       {GetInput{Verbosity: "minimal", Resource: "pods", Name: "x", AllNamespaces: true}, ErrInvalidArgument},
		"named without ns":      {GetInput{Verbosity: "minimal", Resource: "pods", Name: "x"}, ErrScope},
		"cluster named with ns": {GetInput{Verbosity: "minimal", Resource: "nodes", Name: "n1", Namespace: "x"}, ErrScope},
	}
	for name, tc := range cases {
		_, err := s.call(c, tc.in)
		s.ErrorIs(err, tc.want, name)
	}
}

func (s *getSuite) TestTableErrorsPropagate() {
	c := newGetCluster(&fakeTableClient{err: ErrTableUnsupported})
	_, err := s.call(c, GetInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"})
	s.ErrorIs(err, ErrTableUnsupported)

	c = newGetCluster(&fakeTableClient{err: errors.New("boom")})
	_, err = s.call(c, GetInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"})
	s.ErrorContains(err, "boom")
}

func (s *getSuite) TestTableWithoutNameColumn() {
	c := newGetCluster(&fakeTableClient{tables: map[string]*metav1.Table{"prod": {}}})
	_, err := s.call(c, GetInput{Verbosity: "standard", Resource: "pods", Namespace: "prod"})
	s.ErrorContains(err, "no Name column")
}

func (s *getSuite) objects() []runtime.Object {
	return []runtime.Object{
		unstructuredObject("v1", "Pod", "prod", "web-1", map[string]any{"spec": map[string]any{"nodeName": "n1"}}),
		unstructuredObject("v1", "Node", "", "n1", nil),
		unstructuredObject("v1", "Secret", "prod", "db", map[string]any{"data": map[string]any{"pw": secretPayload}}),
		unstructuredObject("example.com/v1", "Widget", "prod", "w1", map[string]any{"spec": map[string]any{"size": int64(3)}}),
	}
}

func (s *getSuite) TestSingleObjectYAMLPerVerbosity() {
	c := newGetCluster(podTables(), s.objects()...)
	in := GetInput{Resource: "pod", Name: "web-1", Namespace: "prod"}

	in.Verbosity = "minimal"
	s.Equal("apiVersion: v1\nkind: Pod\nmetadata:\n  name: web-1\n  namespace: prod\n", s.text(c, in))
	in.Verbosity = "full"
	s.Contains(s.text(c, in), "nodeName: n1")
}

func (s *getSuite) TestClusterScopedObject() {
	c := newGetCluster(podTables(), s.objects()...)
	out := s.text(c, GetInput{Verbosity: "minimal", Resource: "node", Name: "n1"})
	s.Equal("apiVersion: v1\nkind: Node\nmetadata:\n  name: n1\n", out)
}

func (s *getSuite) TestCRDObject() {
	c := newGetCluster(podTables(), s.objects()...)
	out := s.text(c, GetInput{Verbosity: "standard", Resource: "widgets.example.com", Name: "w1", Namespace: "prod"})
	s.Contains(out, "kind: Widget")
	s.Contains(out, "size: 3")
}

func (s *getSuite) TestSecretRedactedAtAllVerbosities() {
	c := newGetCluster(podTables(), s.objects()...)
	for _, v := range []string{"minimal", "standard", "full"} {
		out := s.text(c, GetInput{Verbosity: v, Resource: "secrets", Name: "db", Namespace: "prod"})
		s.NotContains(out, secretPayload, v)
		if v != "minimal" {
			s.Contains(out, "pw: "+RedactedValue, v)
		}
	}
}

func (s *getSuite) TestSecretListShowsNoValues() {
	table := &metav1.Table{
		ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "Name"}, {Name: "Type"}, {Name: "Data"}},
		Rows:              []metav1.TableRow{rawRow("db", "prod", "db", "Opaque", int64(1))},
	}
	for _, in := range []GetInput{
		{Resource: "secrets", Namespace: "prod"},
		{Resource: "secrets", AllNamespaces: true},
	} {
		c := newGetCluster(&fakeTableClient{tables: map[string]*metav1.Table{"prod": table, "": table}}, s.objects()...)
		for _, v := range []string{"minimal", "standard", "full"} {
			in.Verbosity = v
			s.NotContains(s.text(c, in), secretPayload)
		}
	}
}

func (s *getSuite) TestNotFoundWrapped() {
	c := newGetCluster(podTables(), s.objects()...)
	_, err := s.call(c, GetInput{Verbosity: "minimal", Resource: "pods", Name: "missing", Namespace: "prod"})
	s.Require().Error(err)
	s.True(apierrors.IsNotFound(err))
}

func (s *getSuite) TestToolRegisteredAndCallable() {
	srv, err := NewServerWithCluster(newGetCluster(podTables()))
	s.Require().NoError(err)
	res, err := connectClient(s.T(), srv).CallTool(context.Background(), &mcp.CallToolParams{
		Name:      ToolGet,
		Arguments: map[string]any{"verbosity": "minimal", "resource": "pods", "namespace": "prod"},
	})
	s.Require().NoError(err)
	s.False(res.IsError)
	s.Equal("NAME\nweb-1\n", resultText(s.T(), res, 0))
}
