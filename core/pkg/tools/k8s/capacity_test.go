package k8s

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type capacityTestSuite struct {
	suite.Suite
}

func TestCapacityTestSuite(t *testing.T) {
	suite.Run(t, new(capacityTestSuite))
}

// rl builds a resource list; an empty string leaves the resource unset.
func rl(cpu, mem string) corev1.ResourceList {
	out := corev1.ResourceList{}
	if cpu != "" {
		out[corev1.ResourceCPU] = resource.MustParse(cpu)
	}
	if mem != "" {
		out[corev1.ResourceMemory] = resource.MustParse(mem)
	}
	return out
}

// ctr builds a container with the given requests and limits.
func ctr(name string, requests, limits corev1.ResourceList) corev1.Container {
	return corev1.Container{Name: name, Resources: corev1.ResourceRequirements{Requests: requests, Limits: limits}}
}

func (s *capacityTestSuite) TestPodResourcesSumsContainers() {
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{
		ctr("a", rl("100m", "64Mi"), rl("200m", "128Mi")),
		ctr("b", rl("250m", "64Mi"), rl("300m", "256Mi")),
	}}}
	req, lim := podResources(pod)
	s.Equal(resourceTotals{CPUMilli: 350, MemoryBytes: 128 << 20}, req)
	s.Equal(resourceTotals{CPUMilli: 500, MemoryBytes: 384 << 20}, lim)
}

func (s *capacityTestSuite) TestPodResourcesLargerInitRaisesRequest() {
	pod := &corev1.Pod{Spec: corev1.PodSpec{
		InitContainers: []corev1.Container{ctr("init", rl("1", "32Mi"), rl("2", "32Mi"))},
		Containers:     []corev1.Container{ctr("a", rl("100m", "64Mi"), rl("200m", "128Mi"))},
	}}
	req, lim := podResources(pod)
	s.Equal(resourceTotals{CPUMilli: 1000, MemoryBytes: 64 << 20}, req)
	s.Equal(resourceTotals{CPUMilli: 2000, MemoryBytes: 128 << 20}, lim)
}

func (s *capacityTestSuite) TestPodResourcesSidecarIsAdded() {
	always := corev1.ContainerRestartPolicyAlways
	side := ctr("side", rl("50m", "16Mi"), rl("50m", "16Mi"))
	side.RestartPolicy = &always
	pod := &corev1.Pod{Spec: corev1.PodSpec{
		InitContainers: []corev1.Container{side},
		Containers:     []corev1.Container{ctr("a", rl("100m", "64Mi"), rl("200m", "128Mi"))},
	}}
	req, lim := podResources(pod)
	s.Equal(resourceTotals{CPUMilli: 150, MemoryBytes: 80 << 20}, req)
	s.Equal(resourceTotals{CPUMilli: 250, MemoryBytes: 144 << 20}, lim)
}

func (s *capacityTestSuite) TestPodResourcesMissingLimitZeroesThatResource() {
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{
		ctr("a", rl("100m", "64Mi"), rl("200m", "128Mi")),
		ctr("b", rl("100m", "64Mi"), rl("300m", "")),
	}}}
	req, lim := podResources(pod)
	s.Equal(resourceTotals{CPUMilli: 200, MemoryBytes: 128 << 20}, req)
	s.Equal(resourceTotals{CPUMilli: 500}, lim)
}

func (s *capacityTestSuite) TestPodResourcesEmpty() {
	req, lim := podResources(&corev1.Pod{})
	s.Equal(resourceTotals{}, req)
	s.Equal(resourceTotals{}, lim)
	req, lim = podResources(&corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "a"}}}})
	s.Equal(resourceTotals{}, req)
	s.Equal(resourceTotals{}, lim)
}

func (s *capacityTestSuite) TestContainerResources() {
	pod := &corev1.Pod{Spec: corev1.PodSpec{
		InitContainers: []corev1.Container{ctr("init", rl("1", ""), nil)},
		Containers:     []corev1.Container{ctr("a", rl("100m", "64Mi"), rl("", "128Mi"))},
	}}
	req, lim := containerResources(pod, "a")
	s.Equal(resourceTotals{CPUMilli: 100, MemoryBytes: 64 << 20}, req)
	s.Equal(resourceTotals{MemoryBytes: 128 << 20}, lim)
	req, _ = containerResources(pod, "init")
	s.Equal(int64(1000), req.CPUMilli)
	req, lim = containerResources(pod, "missing")
	s.Equal(resourceTotals{}, req)
	s.Equal(resourceTotals{}, lim)
}

func (s *capacityTestSuite) TestPercentOf() {
	for _, c := range []struct {
		part, whole int64
		want        int
		ok          bool
	}{
		{50, 200, 25, true}, {1, 3, 33, true}, {2, 3, 67, true}, {5, 0, 0, false}, {5, -1, 0, false}, {300, 200, 150, true},
	} {
		got, ok := percentOf(c.part, c.whole)
		s.Equal(c.ok, ok, c)
		s.Equal(c.want, got, c)
	}
	s.Equal("-", percentCell(1, 0))
	s.Equal("33%", percentCell(1, 3))
}

func (s *capacityTestSuite) specs() map[string]*corev1.Pod {
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{
		ctr("a", rl("100m", "100Mi"), rl("", "200Mi")),
		ctr("b", rl("100m", "100Mi"), rl("", "200Mi")),
	}}}
	pod.Namespace, pod.Name = "ns", "web"
	return podSpecs([]corev1.Pod{*pod})
}

func (s *capacityTestSuite) usage() []PodUsage {
	return []PodUsage{
		{Namespace: "ns", Name: "web", Containers: []ContainerUsage{
			{Name: "a", CPUMilli: 50, MemoryBytes: 50 << 20}, {Name: "b", CPUMilli: 100, MemoryBytes: 150 << 20},
		}},
		{Namespace: "ns", Name: "ghost", Containers: []ContainerUsage{{Name: "x", CPUMilli: 5, MemoryBytes: 1 << 20}}},
	}
}

func (s *capacityTestSuite) TestPodUsageRowsAggregates() {
	rows := podUsageRows(s.usage(), s.specs(), false)
	s.Require().Len(rows, 2)
	s.Equal(usageRow{
		Namespace: "ns", Name: "web", Usage: resourceTotals{CPUMilli: 150, MemoryBytes: 200 << 20},
		Requests: resourceTotals{CPUMilli: 200, MemoryBytes: 200 << 20}, Limits: resourceTotals{MemoryBytes: 400 << 20},
	}, rows[0])
	s.Equal(usageRow{Namespace: "ns", Name: "ghost", Usage: resourceTotals{CPUMilli: 5, MemoryBytes: 1 << 20}}, rows[1])
	text := renderUsageRows(rows, targetPods, false, 2, sortByCPU)
	s.Contains(text, "\nghost\t5m\t-\t1Mi\t-\t-")
	s.Contains(text, "\nweb\t150m\t75%\t200Mi\t100%\t50%")
}

func (s *capacityTestSuite) TestPodUsageRowsPerContainer() {
	rows := podUsageRows(s.usage(), s.specs(), true)
	s.Require().Len(rows, 3)
	s.Equal("web/a", rows[0].Name)
	s.Equal("web/b", rows[1].Name)
	s.Equal(resourceTotals{CPUMilli: 100, MemoryBytes: 100 << 20}, rows[0].Requests)
	s.Equal("ghost/x", rows[2].Name)
	s.Equal(resourceTotals{}, rows[2].Requests)
}

func (s *capacityTestSuite) TestNodeUsageRowsAndRender() {
	node := &corev1.Node{}
	node.Name = "node-1"
	node.Status.Allocatable = rl("4", "8Gi")
	rows := nodeUsageRows([]NodeUsage{
		{Name: "node-1", CPUMilli: 1000, MemoryBytes: 2 << 30},
		{Name: "node-2", CPUMilli: 10, MemoryBytes: 1 << 20},
	}, map[string]*corev1.Node{"node-1": node})
	s.Equal(resourceTotals{CPUMilli: 4000, MemoryBytes: 8 << 30}, rows[0].Allocatable)
	s.Equal(resourceTotals{}, rows[1].Allocatable)
	s.Equal("NAME\tCPU\tCPU%\tMEM\tMEM%\nnode-1\t1000m\t25%\t2048Mi\t25%\nnode-2\t10m\t-\t1Mi\t-",
		renderUsageRows(rows, targetNodes, false, 2, sortByCPU))
}

func (s *capacityTestSuite) TestRenderFooterAndNamespace() {
	rows := []usageRow{{Namespace: "ns", Name: "p"}}
	text := renderUsageRows(rows, targetPods, true, 3, sortByMemory)
	s.Equal("NAMESPACE\tNAME\tCPU\tCPU%REQ\tMEM\tMEM%REQ\tMEM%LIM\nns\tp\t0m\t-\t0Mi\t-\t-\n[showing 1 of 3 by memory; raise limit or try sort_by=cpu]", text)
	s.NotContains(renderUsageRows(rows, targetPods, false, 1, sortByCPU), "showing")
}

func (s *capacityTestSuite) TestSortUsageRows() {
	mk := func(name string, cpu, mem int64) usageRow {
		return usageRow{Name: name, Usage: resourceTotals{CPUMilli: cpu, MemoryBytes: mem}}
	}
	rows := []usageRow{mk("b", 10, 5), mk("a", 10, 9), mk("c", 30, 1)}
	names := func() []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.Name
		}
		return out
	}
	sortUsageRows(rows, sortByCPU)
	s.Equal([]string{"c", "a", "b"}, names())
	sortUsageRows(rows, sortByMemory)
	s.Equal([]string{"a", "b", "c"}, names())
	rows = []usageRow{mk("b", 1, 1), mk("c", 1, 1), mk("a", 1, 1)}
	sortUsageRows(rows, sortByCPU)
	s.Equal([]string{"a", "b", "c"}, names())
	rows = []usageRow{mk("b", 9, 9), mk("a", 1, 1)}
	sortUsageRows(rows, sortByName)
	s.Equal([]string{"a", "b"}, names())
}

func (s *capacityTestSuite) TestSortUsageRowsIsStable() {
	// Rows with equal sort key, namespace and name keep their input order.
	mk := func(tag int64) usageRow {
		return usageRow{Namespace: "ns", Name: "same", Usage: resourceTotals{CPUMilli: 5, MemoryBytes: 5}, Requests: resourceTotals{CPUMilli: tag}}
	}
	for _, sortBy := range []string{sortByCPU, sortByMemory, sortByName} {
		rows := []usageRow{mk(1), mk(2), mk(3), mk(4)}
		sortUsageRows(rows, sortBy)
		for i, r := range rows {
			s.Equal(int64(i+1), r.Requests.CPUMilli, sortBy)
		}
	}
}

func (s *capacityTestSuite) TestRenderFooterHintsOtherSort() {
	rows := []usageRow{{Name: "p"}}
	s.Contains(renderUsageRows(rows, targetPods, false, 2, sortByCPU), "[showing 1 of 2 by cpu; raise limit or try sort_by=memory]")
	s.Contains(renderUsageRows(rows, targetPods, false, 2, sortByName), "try sort_by=memory]")
	s.Contains(renderUsageRows(rows, targetPods, false, 2, sortByMemory), "try sort_by=cpu]")
}

func (s *capacityTestSuite) TestRenderFooterHintsPressureForNodes() {
	rows := []usageRow{{Name: "n1"}, {Name: "n2"}}
	s.Contains(renderUsageRows(rows, targetNodes, false, 5, sortByCPU), "[showing 2 of 5 by cpu; raise limit or try sort_by=pressure]")
	s.Contains(renderUsageRows(rows, targetNodes, false, 5, sortByMemory), "try sort_by=pressure]")
	s.Contains(renderUsageRows(rows, targetNodes, false, 5, sortByPressure), "[showing 2 of 5 by pressure; raise limit or try sort_by=cpu]")
	s.Contains(renderUsageRows(rows, targetPods, false, 5, sortByCPU), "try sort_by=memory]")
}

func (s *capacityTestSuite) TestPressureOf() {
	alloc := resourceTotals{CPUMilli: 1000, MemoryBytes: 1000}
	use := func(cpu, mem int64, a resourceTotals) usageRow {
		return usageRow{Usage: resourceTotals{CPUMilli: cpu, MemoryBytes: mem}, Allocatable: a}
	}
	s.InDelta(0.9, pressureOf(use(900, 400, alloc)), 1e-9)
	s.InDelta(0.95, pressureOf(use(100, 950, alloc)), 1e-9)
	s.Equal(-1.0, pressureOf(use(900, 400, resourceTotals{})))
	s.InDelta(0.9, pressureOf(use(900, 999, resourceTotals{CPUMilli: 1000})), 1e-9)
	s.InDelta(0.5, pressureOf(use(900, 500, resourceTotals{MemoryBytes: 1000})), 1e-9)
}

func (s *capacityTestSuite) TestSortUsageRowsByPressure() {
	alloc := resourceTotals{CPUMilli: 1000, MemoryBytes: 1000}
	mk := func(name string, cpu, mem int64, a resourceTotals) usageRow {
		return usageRow{Name: name, Usage: resourceTotals{CPUMilli: cpu, MemoryBytes: mem}, Allocatable: a}
	}
	rows := []usageRow{
		mk("unknown", 5000, 5000, resourceTotals{}), mk("warm", 600, 300, alloc),
		mk("tie-b", 500, 100, alloc), mk("hot", 100, 950, alloc), mk("tie-a", 100, 500, alloc),
	}
	sortUsageRows(rows, sortByCPU)
	s.Equal("unknown", rows[0].Name)
	sortUsageRows(rows, sortByPressure)
	s.Equal([]string{"hot", "warm", "tie-a", "tie-b", "unknown"}, usageNames(rows))
}

func (s *capacityTestSuite) TestRenderNodeSuffix() {
	const suffix = ".us-west-2.compute.internal"
	rows := []usageRow{{Name: "ip-10-0-1-1" + suffix}, {Name: "ip-10-0-1-2" + suffix}, {Name: "other.example.com"}}
	text := renderUsageRows(rows[:2], targetNodes, false, 3, sortByCPU)
	s.Contains(text, "\nip-10-0-1-1\t0m")
	s.NotContains(text, "ip-10-0-1-1"+suffix)
	s.Contains(text, "\nNAME: suffix \""+suffix+"\" stripped\n[showing 2 of 3")
	s.Equal("ip-10-0-1-1"+suffix, rows[0].Name, "rows keep the full name")

	mixed := renderUsageRows(rows, targetNodes, false, 3, sortByCPU)
	s.Contains(mixed, "ip-10-0-1-1"+suffix)
	s.NotContains(mixed, "suffix")
	s.NotContains(renderUsageRows(rows[:1], targetNodes, false, 1, sortByCPU), "suffix")
	s.NotContains(renderUsageRows(rows[:2], targetPods, false, 2, sortByCPU), "suffix")
	s.Contains(renderUsageRows(rows[:2], targetPods, false, 2, sortByCPU), "ip-10-0-1-1"+suffix)
}

func (s *capacityTestSuite) TestLimitRows() {
	rows := make([]usageRow, 40)
	s.Len(limitRows(rows, 0), defaultTopLimit)
	s.Len(limitRows(rows, noTopLimit), 40)
	s.Len(limitRows(rows, 3), 3)
	s.Len(limitRows(rows, 100), 40)
}

// failingCluster resolves kinds but fails every list.
type failingCluster struct {
	Cluster
	resolveErr, listErr error
	items               []unstructured.Unstructured
}

func (f failingCluster) ResolveKind(context.Context, string) (APIResource, error) {
	return APIResource{}, f.resolveErr
}

func (f failingCluster) ObjectList(context.Context, GetRequest) (*unstructured.UnstructuredList, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &unstructured.UnstructuredList{Items: f.items}, nil
}

func (s *capacityTestSuite) TestListTypedErrors() {
	ctx := context.Background()
	boom := errors.New("boom")
	_, err := listTyped[corev1.Pod](ctx, failingCluster{resolveErr: boom}, "pods", GetRequest{})
	s.ErrorIs(err, boom)
	_, err = listTyped[corev1.Pod](ctx, failingCluster{listErr: boom}, "pods", GetRequest{})
	s.ErrorIs(err, boom)
	bad := unstructured.Unstructured{Object: map[string]any{"metadata": "oops"}}
	_, err = listTyped[corev1.Pod](ctx, failingCluster{items: []unstructured.Unstructured{bad}}, "pods", GetRequest{})
	s.ErrorContains(err, "reading pods")
}

func (s *capacityTestSuite) TestUsageNoteIsOneLine() {
	s.Equal("note: percentages unavailable, could not read pods: a b c", usageNote("pods", errors.New("a\nb  c")))
}

// nodePod builds a pod with one container requesting cpu and memory.
func nodePod(namespace, name, cpu, mem string, ready bool, restarts int32) corev1.Pod {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	pod := corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{ctr("c", rl(cpu, mem), rl(cpu, mem))}}}
	pod.Namespace, pod.Name = namespace, name
	pod.Status = corev1.PodStatus{
		Phase:             corev1.PodRunning,
		Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: status}},
		ContainerStatuses: []corev1.ContainerStatus{{RestartCount: restarts}, {RestartCount: 1}},
	}
	return pod
}

func testNode() *corev1.Node {
	node := &corev1.Node{}
	node.Name = "node-1"
	node.Status.Allocatable = corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourcePods: resource.MustParse("58"),
	}
	return node
}

func (s *capacityTestSuite) TestNodeAllocationSumsPods() {
	pods := []corev1.Pod{nodePod("a", "p1", "1", "1Gi", true, 0), nodePod("b", "p2", "500m", "512Mi", true, 0)}
	a := nodeAllocation(testNode(), pods)
	s.Equal(resourceTotals{CPUMilli: 1500, MemoryBytes: 1536 << 20}, a.Requests)
	s.Equal(resourceTotals{CPUMilli: 1500, MemoryBytes: 1536 << 20}, a.Limits)
	s.Equal(resourceTotals{CPUMilli: 4000, MemoryBytes: 8 << 30}, a.Allocatable)
	s.Equal(2, a.Pods)
	s.Equal(int64(58), a.PodCapacity)
	s.Equal(allocation{Allocatable: a.Allocatable, PodCapacity: 58}, nodeAllocation(testNode(), nil))
}

func (s *capacityTestSuite) TestNodeAllocationSumsLimitsOfLimitedContainers() {
	pod := corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{
		ctr("a", rl("100m", "64Mi"), rl("200m", "128Mi")),
		ctr("b", rl("100m", "64Mi"), nil),
	}}}
	a := nodeAllocation(testNode(), []corev1.Pod{pod})
	s.Equal(resourceTotals{CPUMilli: 200, MemoryBytes: 128 << 20}, a.Requests)
	s.Equal(resourceTotals{CPUMilli: 200, MemoryBytes: 128 << 20}, a.Limits)
	// The pod-level limit used for MEM%LIM stays 0 when any container is unlimited.
	_, lim := podResources(&pod)
	s.Equal(resourceTotals{}, lim)
}

func (s *capacityTestSuite) TestRenderAllocation() {
	a := allocation{
		Requests:    resourceTotals{CPUMilli: 2000, MemoryBytes: 4 << 30},
		Limits:      resourceTotals{CPUMilli: 5000, MemoryBytes: 4 << 30},
		Allocatable: resourceTotals{CPUMilli: 4000, MemoryBytes: 8 << 30},
		Pods:        23, PodCapacity: 58,
	}
	s.Equal([]string{
		"Allocated:",
		"  cpu requests 2000m/4000m (50%) limits 5000m (125%)",
		"  memory requests 4096Mi/8192Mi (50%) limits 4096Mi (50%)",
		"  pods 23/58",
	}, renderAllocation(a))
	s.Equal([]string{
		"Allocated:",
		"  cpu requests 0m/- (-) limits 0m (-)",
		"  memory requests 0Mi/- (-) limits 0Mi (-)",
		"  pods 0/0",
	}, renderAllocation(allocation{}))
}

func (s *capacityTestSuite) manyPods(n int) []corev1.Pod {
	pods := make([]corev1.Pod, n)
	for i := range pods {
		pods[i] = nodePod("ns", fmt.Sprintf("p%02d", i), "100m", fmt.Sprintf("%dMi", 100+i), true, 0)
	}
	return pods
}

func (s *capacityTestSuite) TestRenderNodePodsOrderAndMarks() {
	pods := []corev1.Pod{
		nodePod("b", "same", "100m", "64Mi", true, 0),
		nodePod("a", "same", "100m", "64Mi", true, 0),
		nodePod("a", "big", "250m", "1Gi", false, 2),
	}
	lines := renderNodePods("node-1", pods, defaultNodePods)
	s.Equal([]string{
		"Pods on node (3):",
		"  a/big  req cpu 250m  req mem 1024Mi  restarts 3  Running not ready",
		"  a/same  req cpu 100m  req mem 64Mi  restarts 1  Running",
		"  b/same  req cpu 100m  req mem 64Mi  restarts 1  Running",
	}, lines)
}

func (s *capacityTestSuite) TestRenderNodePodsLimits() {
	pods := s.manyPods(20)
	lines := renderNodePods("node-1", pods, 15)
	s.Len(lines, 17)
	s.Contains(lines[1], "ns/p19")
	s.Equal("  +5 more; k8s_get_resources kind=pods all_namespaces=true field_selector=spec.nodeName=node-1", lines[16])
	s.Len(renderNodePods("node-1", pods, 2), 4)
	all := renderNodePods("node-1", pods, noNodePodsLimit)
	s.Len(all, 21)
	s.NotContains(all[20], "more")
	s.Len(renderNodePods("node-1", pods, 20), 21)
}

func (s *capacityTestSuite) TestRenderNodePodsEmpty() {
	s.Equal([]string{"Pods on node: none"}, renderNodePods("node-1", nil, 15))
}

func (s *capacityTestSuite) TestPodReadyWithoutCondition() {
	s.False(podReady(&corev1.Pod{}))
}

func (s *capacityTestSuite) TestNodePodsNoteIsOneLine() {
	s.Equal("note: allocation and pods on node unavailable, could not read pods: a b", nodePodsNote(errors.New("a\nb")))
}
