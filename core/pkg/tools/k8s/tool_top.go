package k8s

import (
	"cmp"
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
	// Resource is nodes or pods; the singular forms node and pod are accepted in
	// any case and with surrounding spaces.
	Resource      string `json:"resource" jsonschema:"nodes or pods (singular accepted)"`
	Name          string `json:"name,omitempty" jsonschema:"Single node, or pod (needs namespace); omit to list; not with labelSelector, allNamespaces, sortBy or limit"`
	Namespace     string `json:"namespace,omitempty" jsonschema:"Namespace (pods only; required with name, or use allNamespaces for a list)"`
	AllNamespaces bool   `json:"allNamespaces,omitempty" jsonschema:"All namespaces (pods, list only)"`
	LabelSelector string `json:"labelSelector,omitempty" jsonschema:"Label selector (list only)"`
	// SortBy orders list rows: cpu, memory or name. Empty means not set, which
	// orders by cpu, highest first. Lists only.
	SortBy string `json:"sortBy,omitempty" jsonschema:"Sort order: cpu (default), memory or name (lists only); cpu and memory list the highest first"`
	// Limit caps the returned objects (lists only). 0 means not set: only the
	// hard cap of the resource applies (MaxTopPods for pods, MaxListRows for
	// nodes). The cut is applied after sorting, so the heaviest objects by the
	// sort key are kept.
	Limit int64 `json:"limit,omitempty" jsonschema:"Max pods or nodes (list only); pods at most 100, nodes at most 1000"`
}

// SortBy is a validated top sort order.
type SortBy string

// Valid top sort orders.
const (
	SortByName   SortBy = "name"
	SortByCPU    SortBy = "cpu"
	SortByMemory SortBy = "memory"
)

// validSortBys lists the accepted non-empty sortBy values in documentation
// order. It is the single source for ParseSortBy and its error text; the
// sortBy property description is checked against it by test.
var validSortBys = []SortBy{SortByCPU, SortByMemory, SortByName}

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
// (default cpu, highest first) and capped (warning block) at the Limit, which
// is at most MaxTopPods for pods and MaxListRows for nodes. The order applies
// at every verbosity. Pods at full render one row per container in the order
// sortMetrics gave the containers; the cap counts pods:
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
//	  AllNamespaces; invalid SortBy; SortBy together with Name; invalid Limit
//	  (see topRowCap)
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
	rowCap, err := topRowCap(in.Limit, target.pods, in.Name != "")
	if err != nil {
		return nil, nil, err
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
	entries, warning := capEntries(entries, rowCap, sortBy)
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
// SortByCPU.
//
// Args:
//
//	s: "", "cpu", "memory" or "name"
//
// Returns:
//
//	the sort order
//
// Raises:
//
//	ErrInvalidArgument: any other value; the message lists the values of validSortBys
func ParseSortBy(s string) (SortBy, error) {
	if s == "" {
		return SortByCPU, nil
	}
	names := make([]string, len(validSortBys))
	for i, v := range validSortBys {
		if string(v) == s {
			return v, nil
		}
		names[i] = string(v)
	}
	return "", fmt.Errorf("%w: sortBy %q must be one of: %s", ErrInvalidArgument, s, strings.Join(names, ", "))
}

// topRowCap returns the number of objects a top list may return.
//
// Args:
//
//	limit: TopInput.Limit; 0 means not set
//	pods: true for the pods resource, false for nodes
//	named: true when TopInput.Name is set
//
// Returns:
//
//	limit when it is greater than 0, else the hard cap (MaxTopPods for pods,
//	MaxListRows for nodes)
//
// Raises:
//
//	ErrInvalidArgument: limit < 0
//	ErrInvalidArgument: limit is greater than the hard cap of the resource (the
//	  message states the cap)
//	ErrInvalidArgument: limit > 0 together with named (limit applies to lists only)
func topRowCap(limit int64, pods bool, named bool) (int, error) {
	hard := MaxListRows
	if pods {
		hard = MaxTopPods
	}
	switch {
	case limit < 0:
		return 0, fmt.Errorf("%w: limit must not be negative", ErrInvalidArgument)
	case limit > 0 && named:
		return 0, fmt.Errorf("%w: limit applies to lists only; omit name", ErrInvalidArgument)
	case limit > int64(hard):
		return 0, fmt.Errorf("%w: limit %d exceeds the maximum of %d", ErrInvalidArgument, limit, hard)
	case limit > 0:
		return int(limit), nil
	}
	return hard, nil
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

// sortMetrics orders entries in place (stable), and the containers inside
// every pod entry with the same key.
//
//	cpu:    entries by usage.cpuMilli descending, ties by namespace then name;
//	        containers by cpu descending, ties by container name
//	memory: entries by usage.memBytes descending, ties by namespace then name;
//	        containers by memory descending, ties by container name
//	name:   entries by namespace then name ascending; containers by name ascending
//
// For pods the entry usage is the sum over containers. It runs before
// capEntries, so the MaxListRows / MaxTopPods cut keeps the highest rows for cpu
// and memory.
//
// Args:
//
//	entries: parsed metrics, any order
//	by: validated sort order
func sortMetrics(entries []metricsEntry, by SortBy) {
	for i := range entries {
		containers := entries[i].containers
		sort.SliceStable(containers, func(a, b int) bool { return containerLess(containers[a], containers[b], by) })
	}
	sort.SliceStable(entries, func(a, b int) bool { return entryLess(entries[a], entries[b], by) })
}

// compareUsage orders two usages for a sort key: negative when a ranks before
// b. cpu and memory rank the higher usage first; name does not compare usage.
func compareUsage(a, b usage, by SortBy) int {
	switch by {
	case SortByCPU:
		return cmp.Compare(b.cpuMilli, a.cpuMilli)
	case SortByMemory:
		return cmp.Compare(b.memBytes, a.memBytes)
	}
	return 0
}

// entryLess reports whether a ranks before b: by usage for cpu and memory,
// then by namespace, then by name.
func entryLess(a, b metricsEntry, by SortBy) bool {
	if c := compareUsage(a.usage, b.usage, by); c != 0 {
		return c < 0
	}
	if a.namespace != b.namespace {
		return a.namespace < b.namespace
	}
	return a.name < b.name
}

// containerLess reports whether container a ranks before b: by usage for cpu
// and memory, then by container name.
func containerLess(a, b containerUsage, by SortBy) bool {
	if c := compareUsage(a.usage, b.usage, by); c != 0 {
		return c < 0
	}
	return a.name < b.name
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

// capEntries cuts the (already sorted) entries to max and returns the warning
// text when entries were dropped, "" otherwise. The text always starts with
// "truncated: returned <max> of <total> objects" and then names the order that
// decided which objects were kept.
//
// Args:
//
//	entries: sorted metrics entries
//	max: cap from topRowCap; must be > 0
//	by: the sort order that produced entries
//
// Returns:
//
//	the first max entries (the input slice when len(entries) <= max) and the warning
func capEntries(entries []metricsEntry, max int, by SortBy) ([]metricsEntry, string) {
	if len(entries) <= max {
		return entries, ""
	}
	const narrow = "; narrow with namespace or labelSelector, or set sortBy="
	var how string
	switch by {
	case SortByName:
		how = ", ordered by name" + narrow + "cpu or memory to keep the heaviest"
	case SortByMemory:
		how = ", the highest by memory" + narrow + "cpu or name"
	default:
		how = ", the highest by cpu" + narrow + "memory or name"
	}
	return entries[:max], fmt.Sprintf("truncated: returned %d of %d objects%s", max, len(entries), how)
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

// formatPercent renders used/total as a whole percentage; it is empty when
// total is not positive.
func formatPercent(used, total int64) string {
	if total <= 0 {
		return ""
	}
	return fmt.Sprintf("%d%%", used*100/total)
}
