package k8s

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
)

// metricsGroupVersion is the only metrics API version top reads.
const metricsGroupVersion = "metrics.k8s.io/v1beta1"

// TopInput is the input of the top tool.
type TopInput struct {
	Verbosity string `json:"verbosity" jsonschema:"Output detail: minimal, standard or full"`
	// Resource is exactly "nodes" or "pods" (singular forms "node"/"pod" accepted).
	Resource      string `json:"resource" jsonschema:"nodes or pods"`
	Name          string `json:"name,omitempty" jsonschema:"Single node/pod name; omit to list"`
	Namespace     string `json:"namespace,omitempty" jsonschema:"Namespace (pods)"`
	AllNamespaces bool   `json:"allNamespaces,omitempty" jsonschema:"All namespaces (pods, list only)"`
	LabelSelector string `json:"labelSelector,omitempty" jsonschema:"Label selector (list only)"`
	// SortBy orders rows: name, cpu or memory. Empty means not set, which
	// orders by name (NAMESPACE, NAME). Lists only.
	SortBy string `json:"sortBy,omitempty" jsonschema:"Sort order: name, cpu or memory (lists only)"`
}

// SortBy is a validated top sort order.
type SortBy string

// Valid top sort orders.
const (
	SortByName   SortBy = "name"
	SortByCPU    SortBy = "cpu"
	SortByMemory SortBy = "memory"
)

// topTarget describes what top reads: the core resource that defines scope
// and the metrics.k8s.io resource that holds the usage.
type topTarget struct {
	pods    bool
	core    Resource
	metrics schema.GroupVersionResource
}

// usage is a CPU (millicores) and memory (bytes) pair.
type usage struct {
	cpuMilli int64
	memBytes int64
}

// containerUsage is the usage of one container of a pod.
type containerUsage struct {
	name  string
	usage usage
}

// metricsEntry is one parsed NodeMetrics or PodMetrics object.
type metricsEntry struct {
	namespace  string
	name       string
	timestamp  string
	window     string
	usage      usage // node usage, or the sum over containers for a pod
	containers []containerUsage
}

// handleTop reads metrics.k8s.io/v1beta1 NodeMetrics / PodMetrics through
// Dynamic() (no k8s.io/metrics dependency). CPU is formatted as millicores
// ("250m"); memory as a readable Mi/Gi value at standard (formatMemoryReadable)
// and as an exact binary SI quantity at full. TSV, rows ordered by SortBy
// (default NAMESPACE, NAME) and capped at MaxListRows (warning block):
//
//	nodes minimal:  NAME
//	nodes standard: NAME, CPU(cores), CPU%, MEMORY(bytes), MEMORY%
//	nodes full:     NAME, CPU(cores), CPU%, MEMORY(bytes), MEMORY%, TIMESTAMP, WINDOW
//	pods minimal:   [NAMESPACE,] NAME
//	pods standard:  [NAMESPACE,] NAME, CPU(cores), MEMORY(bytes)
//	pods full:      [NAMESPACE,] NAME, CONTAINER, CPU(cores), MEMORY(bytes), TIMESTAMP, WINDOW
//
// NAMESPACE is present for pods only when AllNamespaces is set. Percentages
// are relative to node status.allocatable and empty when it is zero or the
// node is unknown. When allocatable cannot be read (ErrAllocatableUnavailable)
// the percentages are empty and a warning block is added.
//
// Raises:
//
//	ErrInvalidVerbosity: bad verbosity
//	ErrInvalidArgument: Resource not nodes/pods; Name with selector or
//	  AllNamespaces; invalid SortBy; SortBy together with Name
//	ErrScope: from ValidateScope
//	ErrMetricsUnavailable: metrics.k8s.io/v1beta1 absent from discovery, or a
//	  metrics list returned NotFound
//	error: other API errors on the metrics objects, wrapped; an unparsable quantity
//	context.Canceled / context.DeadlineExceeded: ctx done
func (s *server) handleTop(ctx context.Context, _ *mcp.CallToolRequest, in TopInput) (*mcp.CallToolResult, any, error) {
	v, err := ParseVerbosity(in.Verbosity)
	if err != nil {
		return nil, nil, err
	}
	target, err := parseTopResource(in.Resource)
	if err != nil {
		return nil, nil, err
	}
	if in.Name != "" && (in.LabelSelector != "" || in.AllNamespaces) {
		return nil, nil, fmt.Errorf("%w: labelSelector and allNamespaces apply to lists only; omit name", ErrInvalidArgument)
	}
	sortBy, err := ParseSortBy(in.SortBy)
	if err != nil {
		return nil, nil, err
	}
	if in.Name != "" && in.SortBy != "" {
		return nil, nil, fmt.Errorf("%w: sortBy applies to lists only; omit name", ErrInvalidArgument)
	}
	ns, err := ValidateScope(target.core, in.Namespace, in.AllNamespaces, in.Name != "")
	if err != nil {
		return nil, nil, err
	}
	if err := requireMetricsAPI(s.cluster.Discovery()); err != nil {
		return nil, nil, err
	}
	dyn := s.cluster.Dynamic()
	items, err := listMetrics(ctx, dyn, target, ns, in.Name, in.LabelSelector)
	if err != nil {
		return nil, nil, err
	}
	entries, err := parseMetricsItems(items, target.pods)
	if err != nil {
		return nil, nil, err
	}
	sortMetrics(entries, sortBy)
	var warnings []string
	entries, warning := capEntries(entries)
	if warning != "" {
		warnings = append(warnings, warning)
	}
	var tsv TSV
	if target.pods {
		tsv = podsTSV(entries, v, in.AllNamespaces)
	} else {
		allocatable := map[string]usage{}
		if v != VerbosityMinimal {
			var warn string
			if allocatable, warn, err = readAllocatable(ctx, dyn, target.core, in.Name, in.LabelSelector); err != nil {
				return nil, nil, err
			}
			if warn != "" {
				warnings = append(warnings, warn)
			}
		}
		tsv = nodesTSV(entries, allocatable, v)
	}
	out, err := tsv.Render()
	if err != nil {
		return nil, nil, err
	}
	return textResult(out, warnings...), nil, nil
}

// ParseSortBy converts the sortBy argument. The value must match exactly (no
// trimming, no case folding). The empty string means "not set" and yields
// SortByName.
//
// Args:
//
//	s: "", "name", "cpu" or "memory"
//
// Returns:
//
//	the sort order
//
// Raises:
//
//	ErrInvalidArgument: any other value; the message lists the valid values
func ParseSortBy(s string) (SortBy, error) {
	switch SortBy(s) {
	case "":
		return SortByName, nil
	case SortByName, SortByCPU, SortByMemory:
		return SortBy(s), nil
	}
	return "", fmt.Errorf("%w: sortBy %q must be one of: name, cpu, memory", ErrInvalidArgument, s)
}

// readAllocatable returns node allocatable for the percentage columns. An
// ErrAllocatableUnavailable failure is not an error for the caller: the map is
// empty and warning holds the text for a warning block.
func readAllocatable(ctx context.Context, dyn dynamic.Interface, core Resource, name, selector string) (alloc map[string]usage, warning string, err error) {
	alloc, err = nodeAllocatable(ctx, dyn, core, name, selector)
	if errors.Is(err, ErrAllocatableUnavailable) {
		return map[string]usage{}, err.Error(), nil
	}
	return alloc, "", err
}

// sortMetrics orders entries in place (stable): by name (namespace, then
// name), or by cpu / memory usage descending with ties by namespace and name.
// It runs before capEntries so the MaxListRows cut keeps the highest rows.
//
// Args:
//
//	entries: parsed metrics, any order
//	by: validated sort order
func sortMetrics(entries []metricsEntry, by SortBy) {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		switch by {
		case SortByCPU:
			if a.usage.cpuMilli != b.usage.cpuMilli {
				return a.usage.cpuMilli > b.usage.cpuMilli
			}
		case SortByMemory:
			if a.usage.memBytes != b.usage.memBytes {
				return a.usage.memBytes > b.usage.memBytes
			}
		}
		if a.namespace != b.namespace {
			return a.namespace < b.namespace
		}
		return a.name < b.name
	})
}

// parseTopResource maps the resource argument to nodes or pods.
func parseTopResource(arg string) (topTarget, error) {
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "nodes", "node":
		return topTarget{
			core:    Resource{GVR: schema.GroupVersionResource{Version: "v1", Resource: "nodes"}},
			metrics: schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "nodes"},
		}, nil
	case "pods", "pod":
		return topTarget{
			pods:    true,
			core:    Resource{GVR: schema.GroupVersionResource{Version: "v1", Resource: "pods"}, Namespaced: true},
			metrics: schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"},
		}, nil
	}
	return topTarget{}, fmt.Errorf("%w: resource %q must be nodes or pods", ErrInvalidArgument, arg)
}

// requireMetricsAPI checks that discovery serves metrics.k8s.io/v1beta1.
func requireMetricsAPI(d discovery.DiscoveryInterface) error {
	groups, err := d.ServerGroups()
	if err != nil {
		return fmt.Errorf("discovering API groups: %w", err)
	}
	for _, g := range groups.Groups {
		for _, gv := range g.Versions {
			if gv.GroupVersion == metricsGroupVersion {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: %s is not served by the cluster (is metrics-server installed?)", ErrMetricsUnavailable, metricsGroupVersion)
}

// listMetrics reads one named metrics object or lists them. A NotFound from a
// list means the metrics API is not backed by a server.
func listMetrics(ctx context.Context, dyn dynamic.Interface, t topTarget, namespace, name, selector string) ([]unstructured.Unstructured, error) {
	res := Resource{GVR: t.metrics, Namespaced: t.pods}
	items, err := getOrList(ctx, resourceClient(dyn, res, namespace), name, selector)
	if err != nil {
		if name == "" && apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %v", ErrMetricsUnavailable, err)
		}
		return nil, fmt.Errorf("reading %s metrics: %w", t.metrics.Resource, err)
	}
	return items, nil
}

// getOrList returns the named object, or the list filtered by selector when
// name is empty. The API error is wrapped with %w exactly once.
func getOrList(ctx context.Context, client dynamic.ResourceInterface, name, selector string) ([]unstructured.Unstructured, error) {
	if name != "" {
		obj, err := client.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("getting %q: %w", name, err)
		}
		return []unstructured.Unstructured{*obj}, nil
	}
	list, err := client.List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("listing: %w", err)
	}
	return list.Items, nil
}

// parseMetricsItems parses metrics objects in the order given; callers order
// them with sortMetrics.
func parseMetricsItems(items []unstructured.Unstructured, pods bool) ([]metricsEntry, error) {
	entries := make([]metricsEntry, 0, len(items))
	for i := range items {
		e, err := parseMetrics(&items[i], pods)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// parseMetrics converts a NodeMetrics or PodMetrics object.
//
// Raises:
//
//	error: a usage quantity does not parse (the message names the object)
func parseMetrics(obj *unstructured.Unstructured, pod bool) (metricsEntry, error) {
	e := metricsEntry{namespace: obj.GetNamespace(), name: obj.GetName()}
	e.timestamp, _, _ = unstructured.NestedString(obj.Object, "timestamp")
	e.window, _, _ = unstructured.NestedString(obj.Object, "window")
	if !pod {
		u, err := parseUsage(obj, obj.Object["usage"])
		e.usage = u
		return e, err
	}
	containers, _, _ := unstructured.NestedSlice(obj.Object, "containers")
	for _, c := range containers {
		cm, _ := c.(map[string]any)
		name, _ := cm["name"].(string)
		u, err := parseUsage(obj, cm["usage"])
		if err != nil {
			return metricsEntry{}, err
		}
		e.containers = append(e.containers, containerUsage{name: name, usage: u})
		e.usage.cpuMilli += u.cpuMilli
		e.usage.memBytes += u.memBytes
	}
	return e, nil
}

// parseUsage reads the cpu and memory quantities of a usage map; missing
// entries count as zero.
func parseUsage(obj *unstructured.Unstructured, raw any) (usage, error) {
	m, _ := raw.(map[string]any)
	cpu, err := parseQuantity(obj, m, "cpu")
	if err != nil {
		return usage{}, err
	}
	mem, err := parseQuantity(obj, m, "memory")
	if err != nil {
		return usage{}, err
	}
	return usage{cpuMilli: cpu.MilliValue(), memBytes: mem.Value()}, nil
}

// parseQuantity parses m[key]; an absent key yields the zero quantity.
func parseQuantity(obj *unstructured.Unstructured, m map[string]any, key string) (resource.Quantity, error) {
	raw, ok := m[key]
	if !ok {
		return resource.Quantity{}, nil
	}
	text, _ := raw.(string)
	q, err := resource.ParseQuantity(text)
	if err != nil {
		return resource.Quantity{}, fmt.Errorf("metrics for %s %q: invalid %s quantity %v: %w", obj.GetKind(), obj.GetName(), key, raw, err)
	}
	return q, nil
}

// capEntries cuts entries to MaxListRows and returns the warning text when
// entries were dropped.
func capEntries(entries []metricsEntry) ([]metricsEntry, string) {
	if len(entries) <= MaxListRows {
		return entries, ""
	}
	return entries[:MaxListRows], fmt.Sprintf("truncated: returned %d of %d objects; narrow with namespace or labelSelector", MaxListRows, len(entries))
}

// nodeAllocatable maps node names to status.allocatable.
//
// Raises:
//
//	ErrAllocatableUnavailable: the node get/list failed with an API error
//	context.Canceled / context.DeadlineExceeded: unwrapped, ctx done
//	error: an allocatable quantity does not parse (the message names the node)
func nodeAllocatable(ctx context.Context, dyn dynamic.Interface, core Resource, name, selector string) (map[string]usage, error) {
	items, err := getOrList(ctx, resourceClient(dyn, core, ""), name, selector)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", ErrAllocatableUnavailable, err)
	}
	out := make(map[string]usage, len(items))
	for i := range items {
		alloc, _, _ := unstructured.NestedFieldNoCopy(items[i].Object, "status", "allocatable")
		u, err := parseUsage(&items[i], alloc)
		if err != nil {
			return nil, err
		}
		out[items[i].GetName()] = u
	}
	return out, nil
}

// nodesTSV renders node metrics for the verbosity.
func nodesTSV(entries []metricsEntry, allocatable map[string]usage, v Verbosity) TSV {
	var t TSV
	switch v {
	case VerbosityMinimal:
		t.Columns = []string{"NAME"}
	case VerbosityStandard:
		t.Columns = []string{"NAME", "CPU(cores)", "CPU%", "MEMORY(bytes)", "MEMORY%"}
	default:
		t.Columns = []string{"NAME", "CPU(cores)", "CPU%", "MEMORY(bytes)", "MEMORY%", "TIMESTAMP", "WINDOW"}
	}
	for _, e := range entries {
		alloc := allocatable[e.name]
		var row []string
		switch v {
		case VerbosityMinimal:
			row = []string{e.name}
		default:
			row = []string{e.name, formatCPU(e.usage.cpuMilli), formatPercent(e.usage.cpuMilli, alloc.cpuMilli),
				memoryCell(e.usage.memBytes, v), formatPercent(e.usage.memBytes, alloc.memBytes)}
			if v == VerbosityFull {
				row = append(row, e.timestamp, e.window)
			}
		}
		t.Rows = append(t.Rows, row)
	}
	return t
}

// podsTSV renders pod metrics for the verbosity; NAMESPACE leads when
// includeNamespace is set.
func podsTSV(entries []metricsEntry, v Verbosity, includeNamespace bool) TSV {
	var t TSV
	switch v {
	case VerbosityMinimal:
		t.Columns = []string{"NAME"}
	case VerbosityStandard:
		t.Columns = []string{"NAME", "CPU(cores)", "MEMORY(bytes)"}
	default:
		t.Columns = []string{"NAME", "CONTAINER", "CPU(cores)", "MEMORY(bytes)", "TIMESTAMP", "WINDOW"}
	}
	if includeNamespace {
		t.Columns = append([]string{"NAMESPACE"}, t.Columns...)
	}
	for _, e := range entries {
		var rows [][]string
		switch v {
		case VerbosityMinimal:
			rows = [][]string{{e.name}}
		case VerbosityStandard:
			rows = [][]string{{e.name, formatCPU(e.usage.cpuMilli), memoryCell(e.usage.memBytes, v)}}
		default:
			for _, c := range e.containers {
				rows = append(rows, []string{e.name, c.name, formatCPU(c.usage.cpuMilli), memoryCell(c.usage.memBytes, v), e.timestamp, e.window})
			}
			if len(e.containers) == 0 {
				rows = [][]string{{e.name, "", "", "", e.timestamp, e.window}}
			}
		}
		for _, r := range rows {
			if includeNamespace {
				r = append([]string{e.namespace}, r...)
			}
			t.Rows = append(t.Rows, r)
		}
	}
	return t
}

// formatCPU renders millicores like "250m".
func formatCPU(milli int64) string { return fmt.Sprintf("%dm", milli) }

// formatMemory renders bytes as a binary SI quantity: "128Mi", "1Gi", or
// "300Ki" when the value is not a whole number of larger units.
func formatMemory(bytes int64) string {
	return resource.NewQuantity(bytes, resource.BinarySI).String()
}

// memoryCell renders a memory cell: readable at standard, exact otherwise.
func memoryCell(bytes int64, v Verbosity) string {
	if v == VerbosityStandard {
		return formatMemoryReadable(bytes)
	}
	return formatMemory(bytes)
}

// formatMemoryReadable renders bytes for top at standard.
//
//	bytes < 1 Mi:         whole Ki, rounded up ("300Ki"); 0 is "0"
//	1 Mi <= bytes < 1 Gi: whole Mi, rounded to nearest ("414Mi"); a value whose
//	                      rounded Mi is 1024 is "1Gi"
//	bytes >= 1 Gi:        Gi with one decimal, a trailing ".0" dropped
//	                      ("1Gi", "1.5Gi", "12.3Gi")
//
// Args:
//
//	bytes: non-negative byte count
//
// Returns:
//
//	the text
func formatMemoryReadable(bytes int64) string {
	const ki, mi, gi = int64(1) << 10, int64(1) << 20, int64(1) << 30
	switch {
	case bytes == 0:
		return "0"
	case bytes < mi:
		return fmt.Sprintf("%dKi", (bytes+ki-1)/ki)
	case bytes < gi:
		if m := (bytes + mi/2) / mi; m < 1024 {
			return fmt.Sprintf("%dMi", m)
		}
		return "1Gi"
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(bytes)/float64(gi)), ".0") + "Gi"
}

// formatPercent renders used/total as a whole percentage; it is empty when
// total is not positive.
func formatPercent(used, total int64) string {
	if total <= 0 {
		return ""
	}
	return fmt.Sprintf("%d%%", used*100/total)
}
