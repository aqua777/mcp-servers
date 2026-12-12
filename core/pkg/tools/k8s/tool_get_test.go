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

func (s *getSuite) eventsCluster(table *metav1.Table) *fakeCluster {
	return newGetCluster(tableClient("prod", table))
}

func (s *getSuite) TestEventTableCollapsedAtStandard() {
	out := s.text(s.eventsCluster(eventTable()), GetInput{Verbosity: "standard", Resource: "events", Namespace: "prod"})
	s.Equal("LAST SEEN\tTYPE\tREASON\tOBJECT\tFIRST SEEN\tCOUNT\tMESSAGE\n"+
		"2m\tWarning\tBackOff\tpod/web-1\t3h\t10\tBack-off restarting failed container\n"+
		"5m\tNormal\tPulled\tpod/web-1\t3h\t1\tContainer image pulled\n"+
		"3h\tNormal\tScheduled\tpod/web-1\t3h\t1\tAssigned prod/web-1 to n1\n", out)
}

func (s *getSuite) TestEventTableNotCollapsedAtMinimalAndFull() {
	c := s.eventsCluster(eventTable())
	s.Equal(13, strings.Count(s.text(c, GetInput{Verbosity: "minimal", Resource: "events", Namespace: "prod"}), "\n"))
	full := s.text(c, GetInput{Verbosity: "full", Resource: "events", Namespace: "prod"})
	s.Equal(13, strings.Count(full, "\n"))
	s.True(strings.HasPrefix(full, "LAST SEEN\tTYPE\tREASON\tOBJECT\tMESSAGE\tFIRST SEEN\tCOUNT\tNAME\n"), full)
}

func (s *getSuite) TestEventTableTabInMessageStaysInLastCell() {
	t := &metav1.Table{ColumnDefinitions: eventColumnDefinitions(), Rows: []metav1.TableRow{
		eventRow("prod", "e1", "1m", "Warning", "R", "pod/a", "a\tb", "2m", int64(1)),
	}}
	out := s.text(s.eventsCluster(t), GetInput{Verbosity: "standard", Resource: "events", Namespace: "prod"})
	s.Equal("LAST SEEN\tTYPE\tREASON\tOBJECT\tFIRST SEEN\tCOUNT\tMESSAGE\n"+
		"1m\tWarning\tR\tpod/a\t2m\t1\ta\\tb\n", out)
}

func (s *getSuite) TestEventTableAllNamespacesGroupsPerNamespace() {
	t := eventTable()
	t.Rows = append(t.Rows, eventRow("dev", "d1", "1m", "Warning", "BackOff", "pod/web-1", "Back-off restarting failed container", "1h", int64(2)))
	tc := &fakeTableClient{tables: map[string]*metav1.Table{"": t}}
	out := s.text(newGetCluster(tc), GetInput{Verbosity: "standard", Resource: "events", AllNamespaces: true})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	s.Require().Len(lines, 5)
	s.Equal("NAMESPACE\tLAST SEEN\tTYPE\tREASON\tOBJECT\tFIRST SEEN\tCOUNT\tMESSAGE", lines[0])
	s.Equal("prod\t2m\tWarning\tBackOff\tpod/web-1\t3h\t10\tBack-off restarting failed container", lines[1])
	s.Equal("dev\t1m\tWarning\tBackOff\tpod/web-1\t1h\t2\tBack-off restarting failed container", lines[4])
}

func (s *getSuite) TestEventTableTruncationStillWarns() {
	t := &metav1.Table{ColumnDefinitions: eventColumnDefinitions()}
	for i := 0; i < MaxListRows+1; i++ {
		t.Rows = append(t.Rows, eventRow("prod", fmt.Sprintf("e%d", i), "1m", "Warning", "R", "pod/a", fmt.Sprintf("m%d", i), "2m", int64(1)))
	}
	res, err := s.call(s.eventsCluster(t), GetInput{Verbosity: "standard", Resource: "events", Namespace: "prod"})
	s.Require().NoError(err)
	s.Require().Len(res.Content, 2)
	s.Contains(resultText(s.T(), res, 1), "# warning: truncated: returned 1000 rows")
}

func (s *getSuite) TestEventTableShortRowFails() {
	t := eventTable()
	t.Rows[0].Cells = t.Rows[0].Cells[:2]
	_, err := s.call(s.eventsCluster(t), GetInput{Verbosity: "standard", Resource: "events", Namespace: "prod"})
	s.EqualError(err, "events: row 0 has 2 cells, table has 8 columns")
}

func (s *getSuite) TestPodTableUnchangedAtStandardByCollapse() {
	s.Equal("NAME\tREADY\tSTATUS\tRESTARTS\tAGE\nweb-1\t1/1\tRunning\t0\t3d\n",
		s.text(newGetCluster(podTables()), GetInput{Verbosity: "standard", Resource: "pods", Namespace: "prod"}))
}

func (s *getSuite) TestPropertyCases() { runPropertyCases(s.T(), getPropertyCases()) }

// getPropertyCases returns the behavior cases of every get input property.
func getPropertyCases() []propertyCase {
	list := func(in GetInput) GetInput {
		if in.Verbosity == "" {
			in.Verbosity = "minimal"
		}
		if in.Resource == "" {
			in.Resource = "pods"
		}
		return in
	}
	rejectExact := func(property, scenario string, want error, in GetInput) propertyCase {
		return rejectionCaseOf(ToolGet, property, scenario, func(t *testing.T) {
			s := suiteFor(t, &getSuite{})
			_, err := s.call(newGetCluster(podTables(), s.objects()...), in)
			s.ErrorIs(err, want)
		})
	}
	reject := func(property, scenario string, want error, in GetInput) propertyCase {
		return rejectExact(property, scenario, want, list(in))
	}
	return []propertyCase{
		effectCaseOf(ToolGet, "verbosity", "minimal, standard and full change the list columns", func(t *testing.T) {
			s := suiteFor(t, &getSuite{})
			c := newGetCluster(podTables())
			s.Equal("NAME\nweb-1\n", s.text(c, list(GetInput{Namespace: "prod"})))
			s.Equal("NAME\tREADY\tSTATUS\tRESTARTS\tAGE\nweb-1\t1/1\tRunning\t0\t3d\n", s.text(c, list(GetInput{Verbosity: "standard", Namespace: "prod"})))
			s.Equal("NAME\tREADY\tSTATUS\tRESTARTS\tAGE\tIP\tNODE\nweb-1\t1/1\tRunning\t0\t3d\t10.0.0.5\tn1\n", s.text(c, list(GetInput{Verbosity: "full", Namespace: "prod"})))
		}),
		effectCaseOf(ToolGet, "verbosity", "minimal and full change the object shape", func(t *testing.T) {
			s := suiteFor(t, &getSuite{})
			c := newGetCluster(podTables(), s.objects()...)
			one := GetInput{Resource: "pod", Name: "web-1", Namespace: "prod"}
			one.Verbosity = "minimal"
			s.NotContains(s.text(c, one), "nodeName")
			one.Verbosity = "full"
			s.Contains(s.text(c, one), "nodeName: n1")
		}),
		reject("verbosity", "unknown value", ErrInvalidVerbosity, GetInput{Verbosity: "loud", Namespace: "prod"}),
		rejectExact("verbosity", "empty value", ErrInvalidVerbosity, GetInput{Resource: "pods", Namespace: "prod"}),
		effectCaseOf(ToolGet, "resource", "plural, singular and short name resolve to the same GVR", func(t *testing.T) {
			s := suiteFor(t, &getSuite{})
			tc := podTables()
			c := newGetCluster(tc)
			for _, name := range []string{"pods", "pod", "po"} {
				s.text(c, list(GetInput{Resource: name, Namespace: "prod"}))
			}
			s.Require().Len(tc.calls, 3)
			for _, call := range tc.calls {
				s.Equal(schema.GroupVersionResource{Version: "v1", Resource: "pods"}, call.gvr)
			}
		}),
		rejectExact("resource", "empty", ErrInvalidArgument, GetInput{Verbosity: "minimal", Namespace: "prod"}),
		reject("resource", "unknown", ErrUnknownResource, GetInput{Resource: "gadgets", Namespace: "prod"}),
		effectCaseOf(ToolGet, "name", "returns the YAML of one object", func(t *testing.T) {
			s := suiteFor(t, &getSuite{})
			c := newGetCluster(podTables(), s.objects()...)
			s.Equal("apiVersion: v1\nkind: Node\nmetadata:\n  name: n1\n", s.text(c, GetInput{Verbosity: "minimal", Resource: "node", Name: "n1"}))
		}),
		reject("name", "with labelSelector", ErrInvalidArgument, GetInput{Name: "web-1", Namespace: "prod", LabelSelector: "a=b"}),
		reject("name", "with fieldSelector", ErrInvalidArgument, GetInput{Name: "web-1", Namespace: "prod", FieldSelector: "a=b"}),
		reject("name", "with limit", ErrInvalidArgument, GetInput{Name: "web-1", Namespace: "prod", Limit: 5}),
		reject("name", "with allNamespaces", ErrInvalidArgument, GetInput{Name: "web-1", AllNamespaces: true}),
		effectCaseOf(ToolGet, "namespace", "reaches the Table call and selects the object", func(t *testing.T) {
			s := suiteFor(t, &getSuite{})
			tc := podTables()
			c := newGetCluster(tc, s.objects()...)
			s.text(c, list(GetInput{Namespace: "prod"}))
			s.Equal("prod", tc.calls[0].namespace)
			s.Contains(s.text(c, GetInput{Verbosity: "full", Resource: "pod", Name: "web-1", Namespace: "prod"}), "nodeName: n1")
			_, err := s.call(c, GetInput{Verbosity: "full", Resource: "pod", Name: "web-1", Namespace: "dev"})
			s.True(apierrors.IsNotFound(err), "%v", err)
		}),
		reject("namespace", "namespaced list without namespace or allNamespaces", ErrScope, GetInput{}),
		reject("namespace", "together with allNamespaces", ErrScope, GetInput{Namespace: "prod", AllNamespaces: true}),
		reject("namespace", "on a cluster-scoped resource", ErrScope, GetInput{Resource: "nodes", Namespace: "prod"}),
		effectCaseOf(ToolGet, "allNamespaces", "adds NAMESPACE and queries the empty namespace", func(t *testing.T) {
			s := suiteFor(t, &getSuite{})
			tc := podTables()
			s.Equal("NAMESPACE\tNAME\ndev\tweb-2\nprod\tweb-1\n", s.text(newGetCluster(tc), list(GetInput{AllNamespaces: true})))
			s.Equal("", tc.calls[0].namespace)
		}),
		reject("allNamespaces", "with namespace", ErrScope, GetInput{Namespace: "prod", AllNamespaces: true}),
		reject("allNamespaces", "with name", ErrInvalidArgument, GetInput{Name: "web-1", AllNamespaces: true}),
		reject("allNamespaces", "on a cluster-scoped resource", ErrScope, GetInput{Resource: "nodes", AllNamespaces: true}),
		effectCaseOf(ToolGet, "labelSelector", "appears in ListOptions", func(t *testing.T) {
			s := suiteFor(t, &getSuite{})
			tc := podTables()
			s.text(newGetCluster(tc), list(GetInput{Namespace: "prod", LabelSelector: "app=web"}))
			s.Equal(metav1.ListOptions{LabelSelector: "app=web"}, tc.calls[0].opts)
		}),
		reject("labelSelector", "with name", ErrInvalidArgument, GetInput{Name: "web-1", Namespace: "prod", LabelSelector: "a=b"}),
		effectCaseOf(ToolGet, "fieldSelector", "appears in ListOptions", func(t *testing.T) {
			s := suiteFor(t, &getSuite{})
			tc := podTables()
			s.text(newGetCluster(tc), list(GetInput{Namespace: "prod", FieldSelector: "status.phase=Running"}))
			s.Equal(metav1.ListOptions{FieldSelector: "status.phase=Running"}, tc.calls[0].opts)
		}),
		reject("fieldSelector", "with name", ErrInvalidArgument, GetInput{Name: "web-1", Namespace: "prod", FieldSelector: "a=b"}),
		effectCaseOf(ToolGet, "limit", "appears in ListOptions.Limit and a Continue token warns", func(t *testing.T) {
			s := suiteFor(t, &getSuite{})
			tc := podTables()
			tc.tables["prod"].Continue = "next"
			res, err := s.call(newGetCluster(tc), list(GetInput{Namespace: "prod", Limit: 1}))
			s.Require().NoError(err)
			s.Equal(int64(1), tc.calls[0].opts.Limit)
			s.Require().Len(res.Content, 2)
			s.Contains(resultText(t, res, 1), "more rows exist")
		}),
		reject("limit", "negative", ErrInvalidArgument, GetInput{Namespace: "prod", Limit: -1}),
		reject("limit", "above the 1000 cap", ErrInvalidArgument, GetInput{Namespace: "prod", Limit: MaxListRows + 1}),
	}
}
