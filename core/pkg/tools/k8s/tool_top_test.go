package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

type topSuite struct{ suite.Suite }

func TestTopSuite(t *testing.T) { suite.Run(t, new(topSuite)) }

var (
	nodeMetricsGVR = schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "nodes"}
	podMetricsGVR  = schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}
	coreNodesGVR   = schema.GroupVersionResource{Version: "v1", Resource: "nodes"}
)

const metricsTimestamp = "2026-12-11T10:00:00Z"

// metricsResourceLists is getResourceLists plus the metrics.k8s.io group.
func metricsResourceLists() []*metav1.APIResourceList {
	return append(getResourceLists(), &metav1.APIResourceList{
		GroupVersion: "metrics.k8s.io/v1beta1",
		APIResources: []metav1.APIResource{{Name: "nodes", Kind: "NodeMetrics"}, {Name: "pods", Namespaced: true, Kind: "PodMetrics"}},
	})
}

func nodeMetrics(name, cpu, mem string) *unstructured.Unstructured {
	return unstructuredObject("metrics.k8s.io/v1beta1", "NodeMetrics", "", name, map[string]any{
		"timestamp": metricsTimestamp, "window": "30s",
		"usage": map[string]any{"cpu": cpu, "memory": mem},
	})
}

// podMetrics builds PodMetrics; containers are {name, cpu, memory} triples.
func podMetrics(namespace, name string, containers ...[3]string) *unstructured.Unstructured {
	var cs []any
	for _, c := range containers {
		cs = append(cs, map[string]any{"name": c[0], "usage": map[string]any{"cpu": c[1], "memory": c[2]}})
	}
	return unstructuredObject("metrics.k8s.io/v1beta1", "PodMetrics", namespace, name, map[string]any{
		"timestamp": metricsTimestamp, "window": "30s", "containers": cs,
	})
}

func coreNode(name, cpu, mem string) *unstructured.Unstructured {
	return unstructuredObject("v1", "Node", "", name, map[string]any{
		"status": map[string]any{"allocatable": map[string]any{"cpu": cpu, "memory": mem}},
	})
}

// topCluster serves metrics and core nodes from a dynamic fake. Objects are
// created through explicit GVRs because the fake would otherwise guess the
// metrics resource names from their kinds.
func topCluster(lists []*metav1.APIResourceList, metrics map[schema.GroupVersionResource][]*unstructured.Unstructured, nodes ...*unstructured.Unstructured) *fakeCluster {
	c := newFakeCluster(newFakeDiscovery(lists))
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		nodeMetricsGVR: "NodeMetricsList", podMetricsGVR: "PodMetricsList", coreNodesGVR: "NodeList",
	})
	create := func(gvr schema.GroupVersionResource, obj *unstructured.Unstructured) {
		_, err := dyn.Resource(gvr).Namespace(obj.GetNamespace()).Create(context.Background(), obj, metav1.CreateOptions{})
		if err != nil {
			panic(err)
		}
	}
	for gvr, objs := range metrics {
		for _, o := range objs {
			create(gvr, o)
		}
	}
	for _, n := range nodes {
		create(coreNodesGVR, n)
	}
	c.dyn = dyn
	return c
}

func (s *topSuite) top(c Cluster, in TopInput) (string, []string, error) {
	res, _, err := (&server{cluster: c}).handleTop(context.Background(), nil, in)
	if err != nil {
		return "", nil, err
	}
	var extra []string
	for i := 1; i < len(res.Content); i++ {
		extra = append(extra, resultText(s.T(), res, i))
	}
	return resultText(s.T(), res, 0), extra, nil
}

func (s *topSuite) nodeCluster() *fakeCluster {
	return topCluster(metricsResourceLists(),
		map[schema.GroupVersionResource][]*unstructured.Unstructured{nodeMetricsGVR: {
			nodeMetrics("n2", "100m", "256Mi"), nodeMetrics("n1", "250m", "512Mi"), nodeMetrics("n3", "1", "1Gi"),
		}},
		coreNode("n1", "1", "1Gi"), coreNode("n2", "0", "0"))
}

func (s *topSuite) TestNodesVerbosities() {
	c := s.nodeCluster()
	out, _, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "nodes"})
	s.Require().NoError(err)
	s.Equal("NAME\nn1\nn2\nn3\n", out)

	out, _, err = s.top(c, TopInput{Verbosity: "standard", Resource: "node"})
	s.Require().NoError(err)
	s.Equal("NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\nn1\t250m\t25%\t512Mi\t50%\nn2\t100m\t\t256Mi\t\nn3\t1000m\t\t1Gi\t\n", out)

	out, _, err = s.top(c, TopInput{Verbosity: "full", Resource: "Nodes"})
	s.Require().NoError(err)
	want := "NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\tTIMESTAMP\tWINDOW\n" +
		"n1\t250m\t25%\t512Mi\t50%\t" + metricsTimestamp + "\t30s\n" +
		"n2\t100m\t\t256Mi\t\t" + metricsTimestamp + "\t30s\n" +
		"n3\t1000m\t\t1Gi\t\t" + metricsTimestamp + "\t30s\n"
	s.Equal(want, out)
}

func (s *topSuite) TestSingleNode() {
	out, _, err := s.top(s.nodeCluster(), TopInput{Verbosity: "full", Resource: "nodes", Name: "n1"})
	s.Require().NoError(err)
	s.Contains(out, "n1\t250m\t25%\t512Mi\t50%")
	s.NotContains(out, "n2")

	_, _, err = s.top(s.nodeCluster(), TopInput{Verbosity: "minimal", Resource: "nodes", Name: "missing"})
	s.True(apierrors.IsNotFound(err))
	s.NotErrorIs(err, ErrMetricsUnavailable)
}

func (s *topSuite) podCluster() *fakeCluster {
	return topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: {
		podMetrics("prod", "web-2", [3]string{"app", "50m", "64Mi"}),
		podMetrics("prod", "web-1", [3]string{"app", "100m", "128Mi"}, [3]string{"sidecar", "20m", "32Mi"}),
		podMetrics("dev", "api", [3]string{"app", "10m", "16Mi"}),
	}})
}

func (s *topSuite) TestPodsNamespacedVerbosities() {
	c := s.podCluster()
	in := TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"}
	out, _, err := s.top(c, in)
	s.Require().NoError(err)
	s.Equal("NAME\nweb-1\nweb-2\n", out)

	in.Verbosity = "standard"
	out, _, err = s.top(c, in)
	s.Require().NoError(err)
	s.Equal("NAME\tCPU(cores)\tMEMORY(bytes)\nweb-1\t120m\t160Mi\nweb-2\t50m\t64Mi\n", out)

	in.Verbosity = "full"
	out, _, err = s.top(c, in)
	s.Require().NoError(err)
	s.Equal("NAME\tCONTAINER\tCPU(cores)\tMEMORY(bytes)\tTIMESTAMP\tWINDOW\n"+
		"web-1\tapp\t100m\t128Mi\t"+metricsTimestamp+"\t30s\n"+
		"web-1\tsidecar\t20m\t32Mi\t"+metricsTimestamp+"\t30s\n"+
		"web-2\tapp\t50m\t64Mi\t"+metricsTimestamp+"\t30s\n", out)
}

func (s *topSuite) TestPodsAllNamespaces() {
	c := s.podCluster()
	out, _, err := s.top(c, TopInput{Verbosity: "standard", Resource: "pod", AllNamespaces: true})
	s.Require().NoError(err)
	s.Equal("NAMESPACE\tNAME\tCPU(cores)\tMEMORY(bytes)\ndev\tapi\t10m\t16Mi\nprod\tweb-1\t120m\t160Mi\nprod\tweb-2\t50m\t64Mi\n", out)

	out, _, err = s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true})
	s.Require().NoError(err)
	s.Equal("NAMESPACE\tNAME\ndev\tapi\nprod\tweb-1\nprod\tweb-2\n", out)
}

func (s *topSuite) TestSinglePod() {
	out, _, err := s.top(s.podCluster(), TopInput{Verbosity: "standard", Resource: "pods", Namespace: "prod", Name: "web-2"})
	s.Require().NoError(err)
	s.Equal("NAME\tCPU(cores)\tMEMORY(bytes)\nweb-2\t50m\t64Mi\n", out)
}

func (s *topSuite) TestLabelSelectorForwarded() {
	c := s.podCluster()
	dyn := c.dyn.(*dynamicfake.FakeDynamicClient)
	var selectors []string
	dyn.PrependReactor("list", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
		selectors = append(selectors, a.(clienttesting.ListAction).GetListRestrictions().Labels.String())
		return false, nil, nil
	})
	_, _, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", LabelSelector: "app=web"})
	s.Require().NoError(err)
	s.Equal([]string{"app=web"}, selectors)
}

func (s *topSuite) TestInvalidArguments() {
	c := s.podCluster()
	cases := map[string]struct {
		in  TopInput
		err error
	}{
		"verbosity":         {TopInput{Verbosity: "x", Resource: "pods", Namespace: "prod"}, ErrInvalidVerbosity},
		"resource":          {TopInput{Verbosity: "minimal", Resource: "deployments"}, ErrInvalidArgument},
		"name+selector":     {TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Name: "a", LabelSelector: "a=b"}, ErrInvalidArgument},
		"name+all":          {TopInput{Verbosity: "minimal", Resource: "pods", Name: "a", AllNamespaces: true}, ErrInvalidArgument},
		"pods no namespace": {TopInput{Verbosity: "minimal", Resource: "pods"}, ErrScope},
		"nodes namespace":   {TopInput{Verbosity: "minimal", Resource: "nodes", Namespace: "prod"}, ErrScope},
		"sortBy invalid":    {TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", SortBy: "CPU"}, ErrInvalidArgument},
		"sortBy with name":  {TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Name: "a", SortBy: "cpu"}, ErrInvalidArgument},
	}
	for name, tc := range cases {
		_, _, err := s.top(c, tc.in)
		s.ErrorIs(err, tc.err, name)
	}
}

func (s *topSuite) TestMetricsGroupAbsent() {
	c := topCluster(getResourceLists(), nil)
	_, _, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "nodes"})
	s.ErrorIs(err, ErrMetricsUnavailable)
}

func (s *topSuite) TestDiscoveryError() {
	c := newFakeCluster(newGroupsDiscovery(nil, fmt.Errorf("down")))
	_, _, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "nodes"})
	s.Error(err)
	s.NotErrorIs(err, ErrMetricsUnavailable)
}

func (s *topSuite) TestListNotFoundIsUnavailable() {
	c := s.podCluster()
	c.dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(podMetricsGVR.GroupResource(), "")
	})
	_, _, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"})
	s.ErrorIs(err, ErrMetricsUnavailable)
}

func (s *topSuite) TestForbiddenWrapped() {
	c := s.podCluster()
	c.dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(podMetricsGVR.GroupResource(), "", fmt.Errorf("no"))
	})
	_, _, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"})
	s.True(apierrors.IsForbidden(err))
	s.NotErrorIs(err, ErrMetricsUnavailable)
}

// forbidCoreNodes makes every core node get/list fail with Forbidden.
func forbidCoreNodes(c *fakeCluster) {
	c.dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("*", "nodes", func(a clienttesting.Action) (bool, runtime.Object, error) {
		if a.GetResource() == coreNodesGVR {
			return true, nil, apierrors.NewForbidden(coreNodesGVR.GroupResource(), "", fmt.Errorf("no"))
		}
		return false, nil, nil
	})
}

func (s *topSuite) TestNodeAllocatableForbiddenDegradesToWarning() {
	c := s.nodeCluster()
	forbidCoreNodes(c)
	out, extra, err := s.top(c, TopInput{Verbosity: "standard", Resource: "nodes"})
	s.Require().NoError(err)
	s.Equal("NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\nn1\t250m\t\t512Mi\t\nn2\t100m\t\t256Mi\t\nn3\t1000m\t\t1Gi\t\n", out)
	s.Require().Len(extra, 1)
	s.Contains(extra[0], "# warning: node allocatable unavailable: listing: ")
	s.Contains(extra[0], "forbidden")

	out, extra, err = s.top(c, TopInput{Verbosity: "full", Resource: "nodes"})
	s.Require().NoError(err)
	s.Contains(out, "n1\t250m\t\t512Mi\t\t"+metricsTimestamp+"\t30s\n")
	s.Require().Len(extra, 1)
	s.Contains(extra[0], "# warning: node allocatable unavailable: ")

	out, extra, err = s.top(c, TopInput{Verbosity: "standard", Resource: "nodes", Name: "n1"})
	s.Require().NoError(err)
	s.Equal("NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\nn1\t250m\t\t512Mi\t\n", out)
	s.Require().Len(extra, 1)
	s.Contains(extra[0], "# warning: node allocatable unavailable: getting \"n1\": ")
}

func (s *topSuite) TestNodeAllocatableErrorWrapping() {
	c := s.nodeCluster()
	forbidCoreNodes(c)
	_, err := nodeAllocatable(context.Background(), c.dyn, Resource{GVR: coreNodesGVR}, "", "")
	s.ErrorIs(err, ErrAllocatableUnavailable)
	s.True(apierrors.IsForbidden(err))

	_, warn, err := readAllocatable(context.Background(), c.dyn, Resource{GVR: coreNodesGVR}, "", "")
	s.Require().NoError(err)
	s.Contains(warn, "node allocatable unavailable: listing: ")
}

func (s *topSuite) TestNodeAllocatableBadQuantityFails() {
	bad := topCluster(metricsResourceLists(),
		map[schema.GroupVersionResource][]*unstructured.Unstructured{nodeMetricsGVR: {nodeMetrics("n1", "1", "1Gi")}},
		coreNode("n1", "bogus", "1Gi"))
	_, _, err := s.top(bad, TopInput{Verbosity: "full", Resource: "nodes"})
	s.ErrorContains(err, `Node "n1"`)
	s.NotErrorIs(err, ErrAllocatableUnavailable)
}

func (s *topSuite) TestNodeAllocatableContextErrorFailsWithoutWarning() {
	c := s.nodeCluster()
	c.dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("list", "nodes", func(a clienttesting.Action) (bool, runtime.Object, error) {
		if a.GetResource() == coreNodesGVR {
			return true, nil, context.DeadlineExceeded
		}
		return false, nil, nil
	})
	_, _, err := s.top(c, TopInput{Verbosity: "standard", Resource: "nodes"})
	s.ErrorIs(err, context.DeadlineExceeded)
	s.NotErrorIs(err, ErrAllocatableUnavailable)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// The fake client ignores ctx, so a Forbidden error with a done ctx
	// checks that ctx.Err classifies the failure.
	c = s.nodeCluster()
	forbidCoreNodes(c)
	_, err = nodeAllocatable(ctx, c.dyn, Resource{GVR: coreNodesGVR}, "", "")
	s.NotErrorIs(err, ErrAllocatableUnavailable)
	s.ErrorContains(err, "forbidden")
}

func (s *topSuite) TestMinimalMakesNoNodeRequest() {
	c := s.nodeCluster()
	var coreCalls int
	c.dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("*", "nodes", func(a clienttesting.Action) (bool, runtime.Object, error) {
		if a.GetResource() == coreNodesGVR {
			coreCalls++
		}
		return false, nil, nil
	})
	_, _, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "nodes"})
	s.Require().NoError(err)
	s.Zero(coreCalls)
	_, _, err = s.top(c, TopInput{Verbosity: "standard", Resource: "nodes", Name: "n1"})
	s.Require().NoError(err)
	s.Equal(1, coreCalls)
}

func (s *topSuite) TestNodesStandardReadableMemoryAndPercent() {
	c := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{nodeMetricsGVR: {
		nodeMetrics("n1", "250m", "423784Ki"), nodeMetrics("n3", "1", "1610612736"),
	}}, coreNode("n1", "1", "1966080Ki"), coreNode("n3", "2", "3Gi"))
	out, _, err := s.top(c, TopInput{Verbosity: "standard", Resource: "nodes"})
	s.Require().NoError(err)
	s.Equal("NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\nn1\t250m\t25%\t414Mi\t21%\nn3\t1000m\t50%\t1.5Gi\t50%\n", out)
	out, _, err = s.top(c, TopInput{Verbosity: "full", Resource: "nodes"})
	s.Require().NoError(err)
	s.Contains(out, "n1\t250m\t25%\t423784Ki\t21%\t")
}

func (s *topSuite) TestUnparsableQuantityNamesObject() {
	c := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{
		nodeMetricsGVR: {nodeMetrics("n1", "lots", "1Gi")},
		podMetricsGVR:  {podMetrics("prod", "web-1", [3]string{"app", "1m", "wat"})},
	})
	_, _, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "nodes"})
	s.ErrorContains(err, `NodeMetrics "n1"`)
	s.ErrorContains(err, "cpu")
	_, _, err = s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"})
	s.ErrorContains(err, `PodMetrics "web-1"`)
	s.ErrorContains(err, "memory")
}

func (s *topSuite) TestRowCap() {
	var objs []*unstructured.Unstructured
	for i := 0; i < MaxListRows+1; i++ {
		objs = append(objs, podMetrics("prod", fmt.Sprintf("p%04d", i), [3]string{"app", "1m", "1Mi"}))
	}
	c := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: objs})
	out, extra, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"})
	s.Require().NoError(err)
	s.Equal(MaxListRows+1, countLines(out)) // header plus rows
	s.Require().Len(extra, 1)
	s.Contains(extra[0], "# warning: truncated: returned 1000 of 1001 objects")
}

func (s *topSuite) TestFormatPercentGuardsZero() {
	s.Equal("", formatPercent(5, 0))
	s.Equal("", formatPercent(5, -1))
	s.Equal("50%", formatPercent(5, 10))
}

func (s *topSuite) TestMissingUsageCountsAsZero() {
	obj := unstructuredObject("metrics.k8s.io/v1beta1", "NodeMetrics", "", "n1", nil)
	e, err := parseMetrics(obj, false)
	s.Require().NoError(err)
	s.Equal(usage{}, e.usage)
}

func countLines(text string) int {
	n := 0
	for _, r := range text {
		if r == '\n' {
			n++
		}
	}
	return n
}

func (s *topSuite) TestFormatMemoryIsLossless() {
	s.Equal("128Mi", formatMemory(128<<20))
	s.Equal("1Gi", formatMemory(1<<30))
	s.Equal("300Ki", formatMemory(300<<10))
	s.Equal("0", formatMemory(0))
}

func (s *topSuite) TestPodWithoutContainersKeepsRowAtFull() {
	c := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{
		podMetricsGVR: {podMetrics("prod", "idle")},
	})
	out, _, err := s.top(c, TopInput{Verbosity: "full", Resource: "pods", Namespace: "prod"})
	s.Require().NoError(err)
	s.Equal("NAME\tCONTAINER\tCPU(cores)\tMEMORY(bytes)\tTIMESTAMP\tWINDOW\nidle\t\t\t\t"+metricsTimestamp+"\t30s\n", out)
}

func (s *topSuite) TestSmallPodMemoryNotZero() {
	c := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{
		podMetricsGVR: {podMetrics("prod", "tiny", [3]string{"app", "1m", "300Ki"})},
	})
	out, _, err := s.top(c, TopInput{Verbosity: "standard", Resource: "pods", Namespace: "prod"})
	s.Require().NoError(err)
	s.Contains(out, "tiny\t1m\t300Ki")
}

func (s *topSuite) TestFormatMemoryReadable() {
	cases := map[string]struct {
		bytes int64
		want  string
	}{
		"zero":          {0, "0"},
		"300Ki":         {300 << 10, "300Ki"},
		"one byte":      {1, "1Ki"},
		"1Mi":           {1 << 20, "1Mi"},
		"423784Ki":      {423784 << 10, "414Mi"},
		"1023.6Mi":      {1073312154, "1Gi"},
		"1023.4Mi":      {1073137000, "1023Mi"},
		"1Gi":           {1 << 30, "1Gi"},
		"1.5Gi":         {1610612736, "1.5Gi"},
		"12.34Gi":       {13250438471, "12.3Gi"},
		"2Ti":           {2 << 40, "2048Gi"},
		"1Gi plus tiny": {1<<30 + 1, "1Gi"},
	}
	for name, tc := range cases {
		s.Equal(tc.want, formatMemoryReadable(tc.bytes), name)
	}
}

func (s *topSuite) TestParseSortBy() {
	for in, want := range map[string]SortBy{"": SortByName, "name": SortByName, "cpu": SortByCPU, "memory": SortByMemory} {
		got, err := ParseSortBy(in)
		s.Require().NoError(err, in)
		s.Equal(want, got)
	}
	for _, in := range []string{"CPU", " cpu", "usage"} {
		_, err := ParseSortBy(in)
		s.ErrorIs(err, ErrInvalidArgument, in)
		s.Contains(err.Error(), "must be one of: name, cpu, memory")
	}
}

func sortFixture() []metricsEntry {
	return []metricsEntry{
		{namespace: "b", name: "a", usage: usage{cpuMilli: 10, memBytes: 300}},
		{namespace: "a", name: "z", usage: usage{cpuMilli: 50, memBytes: 100}},
		{namespace: "a", name: "y", usage: usage{cpuMilli: 50, memBytes: 100}},
		{namespace: "c", name: "q", usage: usage{cpuMilli: 5, memBytes: 900}},
	}
}

func entryNames(entries []metricsEntry) string {
	var names []string
	for _, e := range entries {
		names = append(names, e.namespace+"/"+e.name)
	}
	return strings.Join(names, " ")
}

func (s *topSuite) TestSortMetrics() {
	e := sortFixture()
	sortMetrics(e, SortByName)
	s.Equal("a/y a/z b/a c/q", entryNames(e))
	e = sortFixture()
	sortMetrics(e, SortByCPU)
	s.Equal("a/y a/z b/a c/q", entryNames(e))
	e = sortFixture()
	sortMetrics(e, SortByMemory)
	s.Equal("c/q b/a a/y a/z", entryNames(e))
	sortMetrics(nil, SortByCPU)
}

func (s *topSuite) TestSortMetricsIsStable() {
	e := []metricsEntry{{namespace: "a", name: "x", timestamp: "1"}, {namespace: "a", name: "x", timestamp: "2"}}
	sortMetrics(e, SortByMemory)
	s.Equal("1", e[0].timestamp)
	s.Equal("2", e[1].timestamp)
}

func (s *topSuite) sortCluster() *fakeCluster {
	return topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: {
		podMetrics("prod", "low", [3]string{"app", "10m", "900Mi"}),
		podMetrics("prod", "high", [3]string{"app", "100m", "64Mi"}, [3]string{"side", "100m", "64Mi"}),
		podMetrics("dev", "mid", [3]string{"app", "150m", "1536Mi"}),
	}})
}

func (s *topSuite) TestPodsSortByCPUAndMemory() {
	c := s.sortCluster()
	out, _, err := s.top(c, TopInput{Verbosity: "standard", Resource: "pods", AllNamespaces: true, SortBy: "cpu"})
	s.Require().NoError(err)
	s.Equal("NAMESPACE\tNAME\tCPU(cores)\tMEMORY(bytes)\nprod\thigh\t200m\t128Mi\ndev\tmid\t150m\t1.5Gi\nprod\tlow\t10m\t900Mi\n", out)

	out, _, err = s.top(c, TopInput{Verbosity: "standard", Resource: "pods", Namespace: "prod", SortBy: "memory"})
	s.Require().NoError(err)
	s.Equal("NAME\tCPU(cores)\tMEMORY(bytes)\nlow\t10m\t900Mi\nhigh\t200m\t128Mi\n", out)

	out, _, err = s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true, SortBy: "memory"})
	s.Require().NoError(err)
	s.Equal("NAMESPACE\tNAME\ndev\tmid\nprod\tlow\nprod\thigh\n", out)

	out, _, err = s.top(c, TopInput{Verbosity: "full", Resource: "pods", Namespace: "dev"})
	s.Require().NoError(err)
	s.Contains(out, "mid\tapp\t150m\t1536Mi\t")
}

func (s *topSuite) TestNodesSortByMemory() {
	out, _, err := s.top(s.nodeCluster(), TopInput{Verbosity: "minimal", Resource: "nodes", SortBy: "memory"})
	s.Require().NoError(err)
	s.Equal("NAME\nn3\nn1\nn2\n", out)
}

func (s *topSuite) TestInvalidSortByMakesNoAPICall() {
	c := s.podCluster()
	dyn := c.dyn.(*dynamicfake.FakeDynamicClient)
	before := len(dyn.Actions()) // fixture creation
	_, _, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", SortBy: "bogus"})
	s.ErrorIs(err, ErrInvalidArgument)
	s.Len(dyn.Actions(), before)
}

func (s *topSuite) rowCapCluster() *fakeCluster {
	var objs []*unstructured.Unstructured
	for i := 0; i < MaxListRows+1; i++ {
		objs = append(objs, podMetrics("prod", fmt.Sprintf("p%04d", i), [3]string{"app", fmt.Sprintf("%dm", i+1), "1Mi"}))
	}
	return topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: objs})
}

func (s *topSuite) TestRowCapKeepsHighestWhenSorted() {
	out, extra, err := s.top(s.rowCapCluster(), TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", SortBy: "cpu"})
	s.Require().NoError(err)
	s.Equal(MaxListRows+1, countLines(out))
	s.NotContains(out, "p0000\n")
	s.Contains(out, "p1000\n")
	s.Require().Len(extra, 1)
	s.Contains(extra[0], "# warning: truncated: returned 1000 of 1001 objects")

	out, _, err = s.top(s.rowCapCluster(), TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod"})
	s.Require().NoError(err)
	s.Contains(out, "p0000\n")
	s.NotContains(out, "p1000\n")
}
