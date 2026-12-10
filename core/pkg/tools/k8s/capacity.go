package k8s

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	// defaultTopLimit is the number of rows k8s_top returns when limit is 0.
	defaultTopLimit = 25
	// noTopLimit is the limit value that returns every row.
	noTopLimit = -1
)

// k8s_top sort orders.
const (
	sortByCPU    = "cpu"
	sortByMemory = "memory"
	sortByName   = "name"
)

// bytesPerMiB converts memory bytes to the MiB shown in tables.
const bytesPerMiB = 1024 * 1024

// resourceTotals is CPU in millicores and memory in bytes.
type resourceTotals struct {
	CPUMilli    int64 `json:"cpu_milli"`
	MemoryBytes int64 `json:"memory_bytes"`
}

// totalsOf reads CPU and memory from a resource list; absent entries are 0.
func totalsOf(rl corev1.ResourceList) resourceTotals {
	return resourceTotals{CPUMilli: rl.Cpu().MilliValue(), MemoryBytes: rl.Memory().Value()}
}

// maxTotals returns the larger value of each resource.
func maxTotals(a, b resourceTotals) resourceTotals {
	return resourceTotals{CPUMilli: max(a.CPUMilli, b.CPUMilli), MemoryBytes: max(a.MemoryBytes, b.MemoryBytes)}
}

// isSidecar reports whether an init container keeps running next to the app containers.
func isSidecar(c *corev1.Container) bool {
	return c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
}

// effectiveTotals sums pick over app and sidecar containers and raises the
// result to the largest regular init container. With requireAll, a resource
// that any app or sidecar container leaves unset is reported as 0.
func effectiveTotals(pod *corev1.Pod, pick func(*corev1.Container) corev1.ResourceList, requireAll bool) resourceTotals {
	var sum, initMax resourceTotals
	cpuAll, memAll := true, true
	count := func(c *corev1.Container) {
		t := totalsOf(pick(c))
		sum.CPUMilli += t.CPUMilli
		sum.MemoryBytes += t.MemoryBytes
		cpuAll = cpuAll && t.CPUMilli > 0
		memAll = memAll && t.MemoryBytes > 0
	}
	for i := range pod.Spec.InitContainers {
		c := &pod.Spec.InitContainers[i]
		if isSidecar(c) {
			count(c)
			continue
		}
		initMax = maxTotals(initMax, totalsOf(pick(c)))
	}
	for i := range pod.Spec.Containers {
		count(&pod.Spec.Containers[i])
	}
	out := maxTotals(sum, initMax)
	if requireAll && !cpuAll {
		out.CPUMilli = 0
	}
	if requireAll && !memAll {
		out.MemoryBytes = 0
	}
	return out
}

// podResources returns the pod's effective requests and limits. Requests are
// the sum over app containers and restartable (sidecar) init containers,
// raised to the largest single regular init container, like the scheduler.
// Limits follow the same rule, but a limit total is reported only for a
// resource that every counted container limits; otherwise that field is 0.
// Pod overhead is ignored.
func podResources(pod *corev1.Pod) (requests, limits resourceTotals) {
	requests = effectiveTotals(pod, func(c *corev1.Container) corev1.ResourceList { return c.Resources.Requests }, false)
	limits = effectiveTotals(pod, func(c *corev1.Container) corev1.ResourceList { return c.Resources.Limits }, true)
	return requests, limits
}

// containerResources returns the requests and limits of the named container
// of pod; both are zero when the pod has no such container.
func containerResources(pod *corev1.Pod, name string) (requests, limits resourceTotals) {
	for _, list := range [][]corev1.Container{pod.Spec.Containers, pod.Spec.InitContainers} {
		for i := range list {
			if list[i].Name == name {
				return totalsOf(list[i].Resources.Requests), totalsOf(list[i].Resources.Limits)
			}
		}
	}
	return resourceTotals{}, resourceTotals{}
}

// percentOf returns part as a whole-number percentage of whole, rounded to the
// nearest integer, and false when whole is not positive.
func percentOf(part, whole int64) (int, bool) {
	if whole <= 0 {
		return 0, false
	}
	return int((part*100 + whole/2) / whole), true
}

// percentCell renders part as a percentage of whole, or "-" without a denominator.
func percentCell(part, whole int64) string {
	p, ok := percentOf(part, whole)
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%d%%", p)
}

// usageRow is one rendered line of k8s_top.
type usageRow struct {
	Namespace   string         `json:"namespace,omitempty"`
	Name        string         `json:"name"` // pod, container ("pod/container") or node name
	Usage       resourceTotals `json:"usage"`
	Requests    resourceTotals `json:"requests"`    // zero when unknown or unset
	Limits      resourceTotals `json:"limits"`      // zero when unknown or unset
	Allocatable resourceTotals `json:"allocatable"` // nodes only
}

// podKey is the lookup key of a pod in the spec map.
func podKey(namespace, name string) string {
	return namespace + "/" + name
}

// podUsageRows builds one row per pod, or per container when perContainer is
// true, from metrics and the pods' specs. Pods missing from specs keep zero
// requests and limits.
func podUsageRows(usage []PodUsage, specs map[string]*corev1.Pod, perContainer bool) []usageRow {
	var rows []usageRow
	for _, p := range usage {
		spec := specs[podKey(p.Namespace, p.Name)]
		if !perContainer {
			row := usageRow{Namespace: p.Namespace, Name: p.Name}
			for _, c := range p.Containers {
				row.Usage.CPUMilli += c.CPUMilli
				row.Usage.MemoryBytes += c.MemoryBytes
			}
			if spec != nil {
				row.Requests, row.Limits = podResources(spec)
			}
			rows = append(rows, row)
			continue
		}
		for _, c := range p.Containers {
			row := usageRow{
				Namespace: p.Namespace, Name: p.Name + "/" + c.Name,
				Usage: resourceTotals{CPUMilli: c.CPUMilli, MemoryBytes: c.MemoryBytes},
			}
			if spec != nil {
				row.Requests, row.Limits = containerResources(spec, c.Name)
			}
			rows = append(rows, row)
		}
	}
	return rows
}

// nodeUsageRows builds one row per node from metrics and node allocatable.
func nodeUsageRows(usage []NodeUsage, nodes map[string]*corev1.Node) []usageRow {
	rows := make([]usageRow, 0, len(usage))
	for _, n := range usage {
		row := usageRow{Name: n.Name, Usage: resourceTotals{CPUMilli: n.CPUMilli, MemoryBytes: n.MemoryBytes}}
		if node := nodes[n.Name]; node != nil {
			row.Allocatable = totalsOf(node.Status.Allocatable)
		}
		rows = append(rows, row)
	}
	return rows
}

// sortUsageRows orders rows by sortBy ("cpu" or "memory": usage descending;
// "name": ascending), ties broken by name. It sorts in place.
func sortUsageRows(rows []usageRow, sortBy string) {
	byName := func(a, b usageRow) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	}
	slices.SortStableFunc(rows, func(a, b usageRow) int {
		switch sortBy {
		case sortByCPU:
			return cmp.Or(cmp.Compare(b.Usage.CPUMilli, a.Usage.CPUMilli), byName(a, b))
		case sortByMemory:
			return cmp.Or(cmp.Compare(b.Usage.MemoryBytes, a.Usage.MemoryBytes), byName(a, b))
		}
		return byName(a, b)
	})
}

// limitRows keeps the first rows allowed by limit: 0 means defaultTopLimit and
// noTopLimit keeps every row.
func limitRows(rows []usageRow, limit int) []usageRow {
	if limit == 0 {
		limit = defaultTopLimit
	}
	if limit == noTopLimit || limit >= len(rows) {
		return rows
	}
	return rows[:limit]
}

// renderUsageRows renders rows as a tab-separated table. Pod tables have
// columns [NAMESPACE] NAME CPU CPU%REQ MEM MEM%REQ MEM%LIM; node tables have
// NAME CPU CPU% MEM MEM%, with percentages of allocatable. Missing
// denominators render "-". When shown < total a footer line reads
// "[showing N of M by <sortBy>; raise limit]". NAMESPACE appears only when
// withNamespace is true.
func renderUsageRows(rows []usageRow, target string, withNamespace bool, total int, sortBy string) string {
	header := []string{"NAME", "CPU", "CPU%REQ", "MEM", "MEM%REQ", "MEM%LIM"}
	if target == targetNodes {
		header = []string{"NAME", "CPU", "CPU%", "MEM", "MEM%"}
	}
	if withNamespace {
		header = append([]string{"NAMESPACE"}, header...)
	}
	table := [][]string{header}
	for _, r := range rows {
		cells := []string{
			r.Name,
			fmt.Sprintf("%dm", r.Usage.CPUMilli),
		}
		if target == targetNodes {
			cells = append(cells, percentCell(r.Usage.CPUMilli, r.Allocatable.CPUMilli),
				fmt.Sprintf("%dMi", r.Usage.MemoryBytes/bytesPerMiB), percentCell(r.Usage.MemoryBytes, r.Allocatable.MemoryBytes))
		} else {
			cells = append(cells, percentCell(r.Usage.CPUMilli, r.Requests.CPUMilli),
				fmt.Sprintf("%dMi", r.Usage.MemoryBytes/bytesPerMiB), percentCell(r.Usage.MemoryBytes, r.Requests.MemoryBytes),
				percentCell(r.Usage.MemoryBytes, r.Limits.MemoryBytes))
		}
		if withNamespace {
			cells = append([]string{r.Namespace}, cells...)
		}
		table = append(table, cells)
	}
	text := tsvRows(table)
	if len(rows) < total {
		text += fmt.Sprintf("\n[showing %d of %d by %s; raise limit]", len(rows), total, sortBy)
	}
	return text
}

// listTyped lists the objects of kind through the cluster and converts each
// to T.
func listTyped[T any](ctx context.Context, cluster Cluster, kind string, req GetRequest) ([]T, error) {
	res, err := cluster.ResolveKind(ctx, kind)
	if err != nil {
		return nil, err
	}
	req.Resource = res
	list, err := cluster.ObjectList(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make([]T, len(list.Items))
	for i := range list.Items {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &out[i]); err != nil {
			return nil, fmt.Errorf("reading %s %q: %w", kind, list.Items[i].GetName(), err)
		}
	}
	return out, nil
}

// podSpecs indexes pods by namespace and name.
func podSpecs(pods []corev1.Pod) map[string]*corev1.Pod {
	out := make(map[string]*corev1.Pod, len(pods))
	for i := range pods {
		out[podKey(pods[i].Namespace, pods[i].Name)] = &pods[i]
	}
	return out
}

// nodeSpecs indexes nodes by name.
func nodeSpecs(nodes []corev1.Node) map[string]*corev1.Node {
	out := make(map[string]*corev1.Node, len(nodes))
	for i := range nodes {
		out[nodes[i].Name] = &nodes[i]
	}
	return out
}

// usageNote is the line that explains missing percentages.
func usageNote(kind string, err error) string {
	return "note: percentages unavailable, could not read " + kind + ": " + strings.Join(strings.Fields(err.Error()), " ")
}
