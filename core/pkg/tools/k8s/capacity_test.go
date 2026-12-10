package k8s

import (
	"context"
	"errors"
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
	s.Equal("NAMESPACE\tNAME\tCPU\tCPU%REQ\tMEM\tMEM%REQ\tMEM%LIM\nns\tp\t0m\t-\t0Mi\t-\t-\n[showing 1 of 3 by memory; raise limit]", text)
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
