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
	// defaultNodePods is the number of pods listed in a Node describe when node_pods is 0.
	defaultNodePods = 15
	// noNodePodsLimit is the node_pods value that lists every pod on the node.
	noNodePodsLimit = -1
)

// nodePodsFieldSelector selects the non-terminated pods bound to a node.
const nodePodsFieldSelector = "spec.nodeName=%s,status.phase!=Succeeded,status.phase!=Failed"

// k8s_top sort orders.
const (
	sortByCPU    = "cpu"
	sortByMemory = "memory"
	sortByName   = "name"
	// sortByPressure orders nodes by the higher of CPU% and MEM% of allocatable.
	sortByPressure = "pressure"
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
	return podResourcesMode(pod, true)
}

// podResourcesMode is podResources with a choice for limits: with
// requireAllLimits false, limits sum every container that sets one (as
// kubectl describe node does) instead of reporting 0 when any is unlimited.
func podResourcesMode(pod *corev1.Pod, requireAllLimits bool) (requests, limits resourceTotals) {
	requests = effectiveTotals(pod, func(c *corev1.Container) corev1.ResourceList { return c.Resources.Requests }, false)
	limits = effectiveTotals(pod, func(c *corev1.Container) corev1.ResourceList { return c.Resources.Limits }, requireAllLimits)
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

// pressureOf returns the higher of the row's CPU and memory usage as a
// fraction of allocatable (1.0 is 100%). It returns -1 when neither
// denominator is known, so such rows sort last. A row with only one known
// denominator uses that one.
func pressureOf(r usageRow) float64 {
	pressure := -1.0
	if r.Allocatable.CPUMilli > 0 {
		pressure = max(pressure, float64(r.Usage.CPUMilli)/float64(r.Allocatable.CPUMilli))
	}
	if r.Allocatable.MemoryBytes > 0 {
		pressure = max(pressure, float64(r.Usage.MemoryBytes)/float64(r.Allocatable.MemoryBytes))
	}
	return pressure
}

// sortUsageRows orders rows by sortBy ("cpu" or "memory": usage descending;
// "pressure": pressureOf descending; "name": ascending), ties broken by
// namespace and name. It sorts in place.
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
		case sortByPressure:
			return cmp.Or(cmp.Compare(pressureOf(b), pressureOf(a)), byName(a, b))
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
// "[showing N of M by <sortBy>; raise limit or try sort_by=<other>]": pods
// suggest memory (cpu when sorted by memory), nodes suggest pressure (cpu when
// sorted by pressure). Node tables drop the domain suffix shared by the shown
// names and state it once in a "NAME: suffix" line before the footer.
// NAMESPACE appears only when withNamespace is true.
func renderUsageRows(rows []usageRow, target string, withNamespace bool, total int, sortBy string) string {
	header := []string{"NAME", "CPU", "CPU%REQ", "MEM", "MEM%REQ", "MEM%LIM"}
	if target == targetNodes {
		header = []string{"NAME", "CPU", "CPU%", "MEM", "MEM%"}
	}
	if withNamespace {
		header = append([]string{"NAMESPACE"}, header...)
	}
	table := [][]string{header}
	suffix := ""
	if target == targetNodes {
		suffix = commonDomainSuffix(usageNames(rows))
	}
	for _, r := range rows {
		cells := []string{
			strings.TrimSuffix(r.Name, suffix),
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
	if suffix != "" {
		text += fmt.Sprintf("\nNAME: suffix %q stripped", suffix)
	}
	if len(rows) < total {
		text += fmt.Sprintf("\n[showing %d of %d by %s; raise limit or try sort_by=%s]", len(rows), total, sortBy, alternateSort(target, sortBy))
	}
	return text
}

// usageNames returns the Name of each row.
func usageNames(rows []usageRow) []string {
	names := make([]string, len(rows))
	for i, r := range rows {
		names[i] = r.Name
	}
	return names
}

// alternateSort is the sort order the limit footer suggests instead of sortBy.
func alternateSort(target, sortBy string) string {
	if target == targetNodes {
		if sortBy == sortByPressure {
			return sortByCPU
		}
		return sortByPressure
	}
	if sortBy == sortByMemory {
		return sortByCPU
	}
	return sortByMemory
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

// allocation is the sum of requests and limits of the non-terminated pods on a node.
type allocation struct {
	Requests    resourceTotals `json:"requests"`
	Limits      resourceTotals `json:"limits"` // per pod, sums the containers that set a limit, like kubectl describe node
	Allocatable resourceTotals `json:"allocatable"`
	Pods        int            `json:"pods"`
	PodCapacity int64          `json:"pod_capacity"`
}

// nodeAllocation sums podResourcesMode (limits of containers that set one) over pods (already filtered to
// non-terminated pods on the node) against the node's allocatable.
func nodeAllocation(node *corev1.Node, pods []corev1.Pod) allocation {
	a := allocation{
		Allocatable: totalsOf(node.Status.Allocatable),
		Pods:        len(pods),
		PodCapacity: node.Status.Allocatable.Pods().Value(),
	}
	for i := range pods {
		req, lim := podResourcesMode(&pods[i], false)
		a.Requests.CPUMilli += req.CPUMilli
		a.Requests.MemoryBytes += req.MemoryBytes
		a.Limits.CPUMilli += lim.CPUMilli
		a.Limits.MemoryBytes += lim.MemoryBytes
	}
	return a
}

// allocationLine renders requests and limits of one resource against its allocatable.
func allocationLine(name, unit string, req, lim, alloc int64, scale int64) string {
	total := "-"
	if alloc > 0 {
		total = fmt.Sprintf("%d%s", alloc/scale, unit)
	}
	return fmt.Sprintf("  %s requests %d%s/%s (%s) limits %d%s (%s)",
		name, req/scale, unit, total, percentCell(req, alloc), lim/scale, unit, percentCell(lim, alloc))
}

// renderAllocation renders the "Allocated:" lines for a node summary:
// "cpu requests 5200m/7910m (66%) limits 9000m (114%)", memory likewise, and
// "pods 23/58". Limits over 100% are shown (overcommit is normal).
func renderAllocation(a allocation) []string {
	return []string{
		"Allocated:",
		allocationLine("cpu", "m", a.Requests.CPUMilli, a.Limits.CPUMilli, a.Allocatable.CPUMilli, 1),
		allocationLine("memory", "Mi", a.Requests.MemoryBytes, a.Limits.MemoryBytes, a.Allocatable.MemoryBytes, bytesPerMiB),
		fmt.Sprintf("  pods %d/%d", a.Pods, a.PodCapacity),
	}
}

// podRestarts sums the restart counts of the pod's containers.
func podRestarts(pod *corev1.Pod) int32 {
	var n int32
	for _, st := range pod.Status.ContainerStatuses {
		n += st.RestartCount
	}
	return n
}

// podReady reports whether the pod's Ready condition is true.
func podReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// renderNodePods renders up to limit pods (limit -1 lists all), largest memory
// request first, ties by namespace and name, one per line
// "<ns>/<name>  req cpu <n>m  req mem <n>Mi  restarts <n>  <phase>[ not ready]",
// followed by a hint naming the node when pods were cut. A node without pods
// renders "Pods on node: none".
func renderNodePods(node string, pods []corev1.Pod, limit int) []string {
	if len(pods) == 0 {
		return []string{"Pods on node: none"}
	}
	type entry struct {
		pod *corev1.Pod
		req resourceTotals
	}
	entries := make([]entry, len(pods))
	for i := range pods {
		req, _ := podResources(&pods[i])
		entries[i] = entry{&pods[i], req}
	}
	slices.SortStableFunc(entries, func(a, b entry) int {
		return cmp.Or(cmp.Compare(b.req.MemoryBytes, a.req.MemoryBytes),
			cmp.Compare(a.pod.Namespace, b.pod.Namespace), cmp.Compare(a.pod.Name, b.pod.Name))
	})
	shown := entries
	if limit != noNodePodsLimit && limit < len(entries) {
		shown = entries[:limit]
	}
	lines := []string{fmt.Sprintf("Pods on node (%d):", len(pods))}
	for _, e := range shown {
		state := string(e.pod.Status.Phase)
		if !podReady(e.pod) {
			state += " not ready"
		}
		lines = append(lines, fmt.Sprintf("  %s/%s  req cpu %dm  req mem %dMi  restarts %d  %s",
			e.pod.Namespace, e.pod.Name, e.req.CPUMilli, e.req.MemoryBytes/bytesPerMiB, podRestarts(e.pod), state))
	}
	if cut := len(entries) - len(shown); cut > 0 {
		lines = append(lines, fmt.Sprintf("  +%d more; k8s_get_resources kind=pods all_namespaces=true field_selector=spec.nodeName=%s", cut, node))
	}
	return lines
}

// nodePodsNote is the single line that replaces the allocation and pod
// sections when the pods on a node cannot be read.
func nodePodsNote(err error) string {
	return "note: allocation and pods on node unavailable, could not read pods: " + strings.Join(strings.Fields(err.Error()), " ")
}
