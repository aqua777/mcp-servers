package k8s

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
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
	s.Equal("NAME\nn3\nn1\nn2\n", out)

	out, _, err = s.top(c, TopInput{Verbosity: "standard", Resource: "node"})
	s.Require().NoError(err)
	s.Equal("NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\nn3\t1000m\t\t1Gi\t\nn1\t250m\t25%\t512Mi\t50%\nn2\t100m\t\t256Mi\t\n", out)

	out, _, err = s.top(c, TopInput{Verbosity: "full", Resource: "Nodes"})
	s.Require().NoError(err)
	want := "NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\tTIMESTAMP\tWINDOW\n" +
		"n3\t1000m\t\t1Gi\t\t" + metricsTimestamp + "\t30s\n" +
		"n1\t250m\t25%\t512Mi\t50%\t" + metricsTimestamp + "\t30s\n" +
		"n2\t100m\t\t256Mi\t\t" + metricsTimestamp + "\t30s\n"
	s.Equal(want, out)

	out, _, err = s.top(c, TopInput{Verbosity: "minimal", Resource: "nodes", SortBy: "name"})
	s.Require().NoError(err)
	s.Equal("NAME\nn1\nn2\nn3\n", out)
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
	s.Equal("NAMESPACE\tNAME\tCPU(cores)\tMEMORY(bytes)\nprod\tweb-1\t120m\t160Mi\nprod\tweb-2\t50m\t64Mi\ndev\tapi\t10m\t16Mi\n", out)

	out, _, err = s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true})
	s.Require().NoError(err)
	s.Equal("NAMESPACE\tNAME\nprod\tweb-1\nprod\tweb-2\ndev\tapi\n", out)

	out, _, err = s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true, SortBy: "name"})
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
		"sortBy name+name":  {TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Name: "a", SortBy: "name"}, ErrInvalidArgument},
		"limit negative":    {TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Limit: -1}, ErrInvalidArgument},
		"limit above pods":  {TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Limit: MaxTopPods + 1}, ErrInvalidArgument},
		"limit above nodes": {TopInput{Verbosity: "minimal", Resource: "nodes", Limit: MaxListRows + 1}, ErrInvalidArgument},
		"limit with name":   {TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Name: "a", Limit: 1}, ErrInvalidArgument},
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
	s.Equal("NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\nn3\t1000m\t\t1Gi\t\nn1\t250m\t\t512Mi\t\nn2\t100m\t\t256Mi\t\n", out)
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
	s.Equal("NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\nn3\t1000m\t50%\t1.5Gi\t50%\nn1\t250m\t25%\t414Mi\t21%\n", out)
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

func (s *topSuite) TestParseSortBy() {
	for in, want := range map[string]SortBy{"": SortByCPU, "name": SortByName, "cpu": SortByCPU, "memory": SortByMemory} {
		got, err := ParseSortBy(in)
		s.Require().NoError(err, in)
		s.Equal(want, got)
	}
	s.Equal([]SortBy{SortByCPU, SortByMemory, SortByName}, validSortBys)
	for _, in := range []string{"CPU", " cpu", "usage"} {
		_, err := ParseSortBy(in)
		s.ErrorIs(err, ErrInvalidArgument, in)
		s.EqualError(err, fmt.Sprintf("%s: sortBy %q must be one of: cpu, memory, name", ErrInvalidArgument, in))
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
	sortMetrics([]metricsEntry{}, SortByName)
}

func (s *topSuite) TestSortMetricsOrdersContainers() {
	build := func() []metricsEntry {
		return []metricsEntry{{namespace: "a", name: "p", containers: []containerUsage{
			{name: "side", usage: usage{cpuMilli: 10, memBytes: 5}},
			{name: "init", usage: usage{cpuMilli: 50, memBytes: 9}},
			{name: "app", usage: usage{cpuMilli: 50, memBytes: 1}},
		}}}
	}
	for by, want := range map[SortBy]string{
		SortByCPU:    "app init side",
		SortByMemory: "init side app",
		SortByName:   "app init side",
	} {
		e := build()
		sortMetrics(e, by)
		var names []string
		for _, c := range e[0].containers {
			names = append(names, c.name)
		}
		s.Equal(want, strings.Join(names, " "), string(by))
	}
}

func (s *topSuite) TestSortMetricsIsStable() {
	const n = 20
	for _, by := range []SortBy{SortByMemory, SortByCPU, SortByName} {
		var e []metricsEntry
		for i := 0; i < n; i++ {
			// Two interleaved usage groups, equal namespace and name, unique markers.
			u := int64(i % 2)
			e = append(e, metricsEntry{namespace: "a", name: "x", timestamp: fmt.Sprintf("%02d", i), usage: usage{cpuMilli: u, memBytes: u}})
		}
		sortMetrics(e, by)
		for i := range e {
			if by == SortByName {
				s.Equal(fmt.Sprintf("%02d", i), e[i].timestamp, "name keeps input order")
				continue
			}
			// Higher usage (odd markers) first; markers ascend inside each group.
			want := 2*(i%(n/2)) + 1 - i/(n/2)
			s.Equal(fmt.Sprintf("%02d", want), e[i].timestamp, "%s position %d", by, i)
		}
	}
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

func (s *topSuite) TestDefaultOrderEqualsCPUAtEveryVerbosity() {
	c := s.sortCluster()
	for _, v := range []string{"minimal", "standard", "full"} {
		for _, all := range []bool{true, false} {
			in := TopInput{Verbosity: v, Resource: "pods", AllNamespaces: all, Namespace: map[bool]string{true: "", false: "prod"}[all]}
			unset, _, err := s.top(c, in)
			s.Require().NoError(err)
			in.SortBy = "cpu"
			explicit, _, err := s.top(c, in)
			s.Require().NoError(err)
			s.Equal(explicit, unset, v)
		}
	}
	out, _, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true})
	s.Require().NoError(err)
	s.Equal("NAMESPACE\tNAME\nprod\thigh\ndev\tmid\nprod\tlow\n", out)
	out, _, err = s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true, SortBy: "name"})
	s.Require().NoError(err)
	s.Equal("NAMESPACE\tNAME\ndev\tmid\nprod\thigh\nprod\tlow\n", out)
}

func (s *topSuite) TestDefaultOrderTiesByNamespaceThenName() {
	c := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: {
		podMetrics("b", "x", [3]string{"app", "50m", "1Mi"}),
		podMetrics("a", "y", [3]string{"app", "50m", "1Mi"}),
		podMetrics("a", "x", [3]string{"app", "50m", "1Mi"}),
		podMetrics("z", "z", [3]string{"app", "60m", "1Mi"}),
	}})
	out, _, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true})
	s.Require().NoError(err)
	s.Equal("NAMESPACE\tNAME\nz\tz\na\tx\na\ty\nb\tx\n", out)
}

func (s *topSuite) TestNamedObjectWithSortByUnset() {
	out, _, err := s.top(s.podCluster(), TopInput{Verbosity: "minimal", Resource: "pods", Namespace: "prod", Name: "web-1"})
	s.Require().NoError(err)
	s.Equal("NAME\nweb-1\n", out)
	out, _, err = s.top(s.nodeCluster(), TopInput{Verbosity: "minimal", Resource: "nodes", Name: "n2"})
	s.Require().NoError(err)
	s.Equal("NAME\nn2\n", out)
}

func (s *topSuite) TestTopRowCap() {
	for name, tc := range map[string]struct {
		limit       int64
		pods, named bool
		want        int
	}{
		"pods unset":        {0, true, false, MaxTopPods},
		"nodes unset":       {0, false, false, MaxListRows},
		"pods limit":        {10, true, false, 10},
		"pods limit at cap": {MaxTopPods, true, false, MaxTopPods},
		"nodes limit":       {1000, false, false, MaxListRows},
		"named unset":       {0, true, true, MaxTopPods},
	} {
		got, err := topRowCap(tc.limit, tc.pods, tc.named)
		s.Require().NoError(err, name)
		s.Equal(tc.want, got, name)
	}
	for name, tc := range map[string]struct {
		limit       int64
		pods, named bool
		msg         string
	}{
		"pods above cap":  {101, true, false, "limit 101 exceeds the maximum of 100"},
		"nodes above cap": {1001, false, false, "limit 1001 exceeds the maximum of 1000"},
		"negative":        {-1, true, false, "limit must not be negative"},
		"with name":       {1, true, true, "limit applies to lists only; omit name"},
	} {
		_, err := topRowCap(tc.limit, tc.pods, tc.named)
		s.ErrorIs(err, ErrInvalidArgument, name)
		s.EqualError(err, ErrInvalidArgument.Error()+": "+tc.msg, name)
	}
}

func (s *topSuite) TestCapEntries() {
	entries := sortFixture()
	got, warn := capEntries(entries, 4, SortByCPU)
	s.Equal(entries, got)
	s.Empty(warn)
	got, warn = capEntries(entries, 5, SortByName)
	s.Equal(entries, got)
	s.Empty(warn)

	got, warn = capEntries(entries, 2, SortByCPU)
	s.Equal(entries[:2], got)
	s.Equal("truncated: returned 2 of 4 objects, the highest by cpu; narrow with namespace or labelSelector, or set sortBy=memory or name", warn)
	_, warn = capEntries(entries, 3, SortByMemory)
	s.Equal("truncated: returned 3 of 4 objects, the highest by memory; narrow with namespace or labelSelector, or set sortBy=cpu or name", warn)
	_, warn = capEntries(entries, 1, SortByName)
	s.Equal("truncated: returned 1 of 4 objects, ordered by name; narrow with namespace or labelSelector, or set sortBy=cpu or memory to keep the heaviest", warn)
}

// rowKeys returns the first two tab-separated cells (NAMESPACE, NAME) of every
// data row.
func rowKeys(out string) []string {
	var keys []string
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n")[1:] {
		cells := strings.Split(line, "\t")
		keys = append(keys, cells[0]+"\t"+cells[1])
	}
	return keys
}

// manyPodKeys returns the NAMESPACE\tNAME keys of the first count pods of
// manyPodMetrics(n) ordered by less over pod indexes.
func manyPodKeys(n, count int, less func(a, b int) bool) []string {
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool { return less(idx[a], idx[b]) })
	var keys []string
	for _, i := range idx[:count] {
		keys = append(keys, manyPodNamespace(i)+"\t"+manyPodName(i))
	}
	return keys
}

func (s *topSuite) manyPodsCluster(n int) *fakeCluster {
	return topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: manyPodMetrics(n)})
}

func (s *topSuite) TestPodCapDefaultOrderKeepsHeaviestByCPU() {
	const warning = "# warning: truncated: returned 100 of 2000 objects, the highest by cpu; narrow with namespace or labelSelector, or set sortBy=memory or name"
	c := s.manyPodsCluster(2000)
	want := manyPodKeys(2000, MaxTopPods, func(a, b int) bool { return manyPodCPU(a) > manyPodCPU(b) })

	out, extra, err := s.top(c, TopInput{Verbosity: "standard", Resource: "pods", AllNamespaces: true})
	s.Require().NoError(err)
	s.Equal(MaxTopPods+1, countLines(out))
	s.Less(len(out), 8192)
	s.Equal([]string{warning}, extra)
	s.Equal(want, rowKeys(out))

	out, extra, err = s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true})
	s.Require().NoError(err)
	s.Equal(MaxTopPods+1, countLines(out))
	s.Equal(want, rowKeys(out))
	s.Equal([]string{warning}, extra)

	out, extra, err = s.top(c, TopInput{Verbosity: "full", Resource: "pods", AllNamespaces: true})
	s.Require().NoError(err)
	s.Equal(3*MaxTopPods+1, countLines(out))
	s.Less(len(out), 40<<10)
	s.Equal([]string{warning}, extra)
	s.Equal(want[0], rowKeys(out)[0])
	s.Equal(want[MaxTopPods-1], rowKeys(out)[3*MaxTopPods-1])
}

func (s *topSuite) TestPodCapSortByMemoryAndName() {
	c := s.manyPodsCluster(2000)
	out, extra, err := s.top(c, TopInput{Verbosity: "standard", Resource: "pods", AllNamespaces: true, SortBy: "memory"})
	s.Require().NoError(err)
	s.Equal(manyPodKeys(2000, MaxTopPods, func(a, b int) bool { return manyPodMemMi(a) > manyPodMemMi(b) }), rowKeys(out))
	s.Equal([]string{"# warning: truncated: returned 100 of 2000 objects, the highest by memory; narrow with namespace or labelSelector, or set sortBy=cpu or name"}, extra)

	out, extra, err = s.top(c, TopInput{Verbosity: "standard", Resource: "pods", AllNamespaces: true, SortBy: "name"})
	s.Require().NoError(err)
	s.Equal(manyPodKeys(2000, MaxTopPods, func(a, b int) bool {
		if manyPodNamespace(a) != manyPodNamespace(b) {
			return manyPodNamespace(a) < manyPodNamespace(b)
		}
		return manyPodName(a) < manyPodName(b)
	}), rowKeys(out))
	s.Equal([]string{"# warning: truncated: returned 100 of 2000 objects, ordered by name; narrow with namespace or labelSelector, or set sortBy=cpu or memory to keep the heaviest"}, extra)
}

func (s *topSuite) TestPodLimit() {
	c := s.manyPodsCluster(2000)
	out, extra, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true, Limit: 10})
	s.Require().NoError(err)
	s.Equal(manyPodKeys(2000, 10, func(a, b int) bool { return manyPodCPU(a) > manyPodCPU(b) }), rowKeys(out))
	s.Equal([]string{"# warning: truncated: returned 10 of 2000 objects, the highest by cpu; narrow with namespace or labelSelector, or set sortBy=memory or name"}, extra)

	small := s.manyPodsCluster(5)
	out, extra, err = s.top(small, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true, Limit: 5})
	s.Require().NoError(err)
	s.Equal(6, countLines(out))
	s.Empty(extra)
}

func (s *topSuite) TestLimitAboveCapMakesNoAPICall() {
	pods := s.manyPodsCluster(3)
	nodes := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{nodeMetricsGVR: manyNodeMetrics(3)})
	for _, tc := range []struct {
		c  *fakeCluster
		in TopInput
	}{
		{pods, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true, Limit: 2000}},
		{pods, TopInput{Verbosity: "minimal", Resource: "pods", AllNamespaces: true, Limit: MaxTopPods + 1}},
		{nodes, TopInput{Verbosity: "minimal", Resource: "nodes", Limit: MaxListRows + 1}},
	} {
		dyn := tc.c.dyn.(*dynamicfake.FakeDynamicClient)
		before := len(dyn.Actions())
		_, _, err := s.top(tc.c, tc.in)
		s.ErrorIs(err, ErrInvalidArgument)
		s.Len(dyn.Actions(), before)
	}
}

func (s *topSuite) TestNodeCapAndLimit() {
	c := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{nodeMetricsGVR: manyNodeMetrics(MaxListRows + 1)})
	out, extra, err := s.top(c, TopInput{Verbosity: "minimal", Resource: "nodes"})
	s.Require().NoError(err)
	s.Equal(MaxListRows+1, countLines(out))
	s.Equal([]string{"# warning: truncated: returned 1000 of 1001 objects, the highest by cpu; narrow with namespace or labelSelector, or set sortBy=memory or name"}, extra)

	out, extra, err = s.top(c, TopInput{Verbosity: "minimal", Resource: "nodes", Limit: 5})
	s.Require().NoError(err)
	idx := make([]int, MaxListRows+1)
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool { return manyNodeCPU(idx[a]) > manyNodeCPU(idx[b]) })
	want := "NAME"
	for _, i := range idx[:5] {
		want += "\n" + manyNodeName(i)
	}
	s.Equal(want+"\n", out)
	s.Equal([]string{"# warning: truncated: returned 5 of 1001 objects, the highest by cpu; narrow with namespace or labelSelector, or set sortBy=memory or name"}, extra)
}

func (s *topSuite) TestContainerOrderAtFull() {
	containers := [][3]string{{"side", "10m", "5Mi"}, {"app", "50m", "1Mi"}, {"init", "50m", "9Mi"}}
	const header = "NAME\tCONTAINER\tCPU(cores)\tMEMORY(bytes)\tTIMESTAMP\tWINDOW\n"
	row := func(name, cpu, mem string) string {
		return "web-1\t" + name + "\t" + cpu + "\t" + mem + "\t" + metricsTimestamp + "\t30s\n"
	}
	app, initRow, side := row("app", "50m", "1Mi"), row("init", "50m", "9Mi"), row("side", "10m", "5Mi")
	for sortBy, want := range map[string]string{
		"":       header + app + initRow + side,
		"cpu":    header + app + initRow + side,
		"memory": header + initRow + side + app,
		"name":   header + app + initRow + side,
	} {
		for seed := int64(0); seed < 20; seed++ {
			shuffled := make([][3]string, len(containers))
			for i, p := range rand.New(rand.NewSource(seed)).Perm(len(containers)) {
				shuffled[i] = containers[p]
			}
			c := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: {
				podMetrics("prod", "web-1", shuffled...),
			}})
			out, _, err := s.top(c, TopInput{Verbosity: "full", Resource: "pods", Namespace: "prod", SortBy: sortBy})
			s.Require().NoError(err)
			s.Equal(want, out, "sortBy=%q seed=%d", sortBy, seed)
		}
	}
}

func (s *topSuite) TestContextCancelledFailsHandleTop() {
	c := s.nodeCluster()
	forbidCoreNodes(c)
	// The fake client ignores ctx, so a Forbidden error with a done ctx checks
	// that ctx.Err classifies the failure.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, _, err := (&server{cluster: c}).handleTop(ctx, nil, TopInput{Verbosity: "standard", Resource: "nodes"})
	s.Require().Error(err)
	s.NotErrorIs(err, ErrAllocatableUnavailable)
	s.ErrorContains(err, "forbidden")
	s.Nil(res)
}

func (s *topSuite) TestPropertyCases() { runPropertyCases(s.T(), topPropertyCases()) }

// topPropertyCases returns the behavior cases of every top input property.
func topPropertyCases() []propertyCase {
	pods := func(in TopInput) TopInput {
		if in.Verbosity == "" {
			in.Verbosity = "minimal"
		}
		if in.Resource == "" {
			in.Resource = "pods"
		}
		return in
	}
	// rejectExact runs the input unchanged against a cluster holding pods
	// and nodes metrics.
	rejectExact := func(property, scenario string, want error, in TopInput) propertyCase {
		return rejectionCaseOf(ToolTop, property, scenario, func(t *testing.T) {
			s := suiteFor(t, &topSuite{})
			_, _, err := s.top(s.podCluster(), in)
			s.ErrorIs(err, want)
		})
	}
	reject := func(property, scenario string, want error, in TopInput) propertyCase {
		return rejectExact(property, scenario, want, pods(in))
	}
	out := func(s *topSuite, c Cluster, in TopInput) string {
		text, _, err := s.top(c, pods(in))
		s.Require().NoError(err)
		return text
	}
	return []propertyCase{
		effectCaseOf(ToolTop, "verbosity", "columns per level", func(t *testing.T) {
			s := suiteFor(t, &topSuite{})
			c := s.nodeCluster()
			s.Equal("NAME\nn3\nn1\nn2\n", out(s, c, TopInput{Resource: "nodes"}))
			s.True(strings.HasPrefix(out(s, c, TopInput{Verbosity: "standard", Resource: "nodes"}), "NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\n"))
			s.True(strings.HasPrefix(out(s, s.podCluster(), TopInput{Verbosity: "full", Namespace: "prod"}), "NAME\tCONTAINER\tCPU(cores)\tMEMORY(bytes)\tTIMESTAMP\tWINDOW\n"))
		}),
		reject("verbosity", "unknown value", ErrInvalidVerbosity, TopInput{Verbosity: "x", Namespace: "prod"}),
		rejectExact("verbosity", "empty value", ErrInvalidVerbosity, TopInput{Resource: "pods", Namespace: "prod"}),
		effectCaseOf(ToolTop, "resource", "singular, mixed case and padded values are accepted", func(t *testing.T) {
			s := suiteFor(t, &topSuite{})
			c := s.nodeCluster()
			want := out(s, c, TopInput{Resource: "nodes"})
			for _, name := range []string{"node", "Nodes", " NODES "} {
				s.Equal(want, out(s, c, TopInput{Resource: name}), name)
			}
			s.Equal("NAME\nweb-1\nweb-2\n", out(s, s.podCluster(), TopInput{Resource: "pod", Namespace: "prod"}))
		}),
		rejectExact("resource", "empty", ErrInvalidArgument, TopInput{Verbosity: "minimal", Namespace: "prod"}),
		reject("resource", "any other resource", ErrInvalidArgument, TopInput{Resource: "deployments"}),
		effectCaseOf(ToolTop, "name", "returns exactly one row", func(t *testing.T) {
			s := suiteFor(t, &topSuite{})
			s.Equal("NAME\nweb-2\n", out(s, s.podCluster(), TopInput{Namespace: "prod", Name: "web-2"}))
			s.Equal("NAME\nn1\n", out(s, s.nodeCluster(), TopInput{Resource: "nodes", Name: "n1"}))
		}),
		reject("name", "with labelSelector", ErrInvalidArgument, TopInput{Namespace: "prod", Name: "web-1", LabelSelector: "a=b"}),
		reject("name", "with allNamespaces", ErrInvalidArgument, TopInput{Name: "web-1", AllNamespaces: true}),
		reject("name", "with sortBy", ErrInvalidArgument, TopInput{Namespace: "prod", Name: "web-1", SortBy: "cpu"}),
		reject("name", "with limit", ErrInvalidArgument, TopInput{Namespace: "prod", Name: "web-1", Limit: 1}),
		reject("name", "pod name without namespace", ErrScope, TopInput{Name: "web-1"}),
		effectCaseOf(ToolTop, "namespace", "scopes the pod list", func(t *testing.T) {
			s := suiteFor(t, &topSuite{})
			s.Equal("NAME\nweb-1\nweb-2\n", out(s, s.podCluster(), TopInput{Namespace: "prod"}))
			s.Equal("NAME\napi\n", out(s, s.podCluster(), TopInput{Namespace: "dev"}))
		}),
		reject("namespace", "for nodes", ErrScope, TopInput{Resource: "nodes", Namespace: "prod"}),
		reject("namespace", "pod list without namespace or allNamespaces", ErrScope, TopInput{}),
		reject("allNamespaces", "for nodes", ErrScope, TopInput{Resource: "nodes", AllNamespaces: true}),
		effectCaseOf(ToolTop, "allNamespaces", "adds NAMESPACE and lists every namespace", func(t *testing.T) {
			s := suiteFor(t, &topSuite{})
			s.Equal("NAMESPACE\tNAME\nprod\tweb-1\nprod\tweb-2\ndev\tapi\n", out(s, s.podCluster(), TopInput{AllNamespaces: true}))
		}),
		effectCaseOf(ToolTop, "labelSelector", "reaches the metrics ListOptions", func(t *testing.T) {
			s := suiteFor(t, &topSuite{})
			c := s.podCluster()
			var selectors []string
			c.dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("list", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
				selectors = append(selectors, a.(clienttesting.ListAction).GetListRestrictions().Labels.String())
				return false, nil, nil
			})
			out(s, c, TopInput{Namespace: "prod", LabelSelector: "app=web"})
			s.Equal([]string{"app=web"}, selectors)
		}),
		effectCaseOf(ToolTop, "sortBy", "cpu, memory and name give three different orders", func(t *testing.T) {
			s := suiteFor(t, &topSuite{})
			c := s.sortCluster()
			s.Equal("NAMESPACE\tNAME\nprod\thigh\ndev\tmid\nprod\tlow\n", out(s, c, TopInput{AllNamespaces: true, SortBy: "cpu"}))
			s.Equal("NAMESPACE\tNAME\ndev\tmid\nprod\tlow\nprod\thigh\n", out(s, c, TopInput{AllNamespaces: true, SortBy: "memory"}))
			s.Equal("NAMESPACE\tNAME\ndev\tmid\nprod\thigh\nprod\tlow\n", out(s, c, TopInput{AllNamespaces: true, SortBy: "name"}))
		}),
		effectCaseOf(ToolTop, "sortBy", "unset equals cpu", func(t *testing.T) {
			s := suiteFor(t, &topSuite{})
			c := s.sortCluster()
			s.Equal(out(s, c, TopInput{AllNamespaces: true, SortBy: "cpu"}), out(s, c, TopInput{AllNamespaces: true}))
		}),
		reject("sortBy", "upper case", ErrInvalidArgument, TopInput{Namespace: "prod", SortBy: "CPU"}),
		reject("sortBy", "padded value", ErrInvalidArgument, TopInput{Namespace: "prod", SortBy: " cpu"}),
		reject("sortBy", "unknown value", ErrInvalidArgument, TopInput{Namespace: "prod", SortBy: "usage"}),
		reject("sortBy", "with name", ErrInvalidArgument, TopInput{Namespace: "prod", Name: "web-1", SortBy: "name"}),
		effectCaseOf(ToolTop, "limit", "shortens the list and warns", func(t *testing.T) {
			s := suiteFor(t, &topSuite{})
			c := s.sortCluster()
			text, extra, err := s.top(c, pods(TopInput{AllNamespaces: true, Limit: 1}))
			s.Require().NoError(err)
			s.Equal("NAMESPACE\tNAME\nprod\thigh\n", text)
			s.Require().Len(extra, 1)
			s.Contains(extra[0], "returned 1 of 3 objects")
		}),
		reject("limit", "negative", ErrInvalidArgument, TopInput{Namespace: "prod", Limit: -1}),
		reject("limit", "above the pod cap", ErrInvalidArgument, TopInput{Namespace: "prod", Limit: MaxTopPods + 1}),
		reject("limit", "above the node cap", ErrInvalidArgument, TopInput{Resource: "nodes", Limit: MaxListRows + 1}),
		reject("limit", "with name", ErrInvalidArgument, TopInput{Namespace: "prod", Name: "web-1", Limit: 1}),
	}
}
