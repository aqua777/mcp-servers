package k8s

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
)

// clusterScopedEventNamespace is where the API server files events of
// cluster-scoped objects.
const clusterScopedEventNamespace = "default"

// DescribeInput is the input of the describe tool.
type DescribeInput struct {
	Verbosity string `json:"verbosity" jsonschema:"Output detail: minimal, standard or full"`
	Resource  string `json:"resource" jsonschema:"Resource: plural, singular, kind, short name, or name.version.group"`
	Name      string `json:"name" jsonschema:"Object name"`
	Namespace string `json:"namespace,omitempty" jsonschema:"Namespace (required for namespaced resources; must be empty for cluster-scoped)"`
}

// handleDescribe returns a structured YAML summary (not kubectl's text layout)
// with these top-level keys:
//
//	summary:           standard only. Ordered list of single-key maps from the
//	                   object's Table (see TableToSummary). Omitted when
//	                   unavailable (warning block instead) or when the Table
//	                   yields no columns besides Name
//	object:            ShapeObject(obj, v)
//	ownerReferences:   copy of metadata.ownerReferences; omitted when none
//	containerStatuses: Pods only. standard: one compact entry per container
//	                   (init, regular, ephemeral) merging spec and status (see
//	                   podContainerSummary); full embeds the complete init and
//	                   regular status entries
//	events:            events whose involvedObject matches the object (kind,
//	                   name, namespace, uid), oldest first, newest
//	                   MaxDescribeEvents kept. Cluster-scoped objects read events
//	                   from namespace "default". standard: events collapsed by
//	                   type, reason and message (see collapseEvents), each with
//	                   type, reason, message, count, firstTimestamp,
//	                   lastTimestamp, and the cap counts groups; full: complete
//	                   raw events
//
// Standard and minimal render the keys in describeKeyOrder; full is
// alphabetical. minimal emits object and ownerReferences only.
//
// At standard one extra Table request is made after the object GET. Its
// failure never fails the call: an ErrSummaryUnavailable becomes a
// "# warning: summary unavailable: ..." content block.
//
// Raises:
//
//	ErrInvalidVerbosity, ErrUnknownResource, ErrAmbiguousResource, ErrScope: as get
//	ErrInvalidArgument: Name empty
//	error: object GET failed (NotFound etc.), wrapped
//	error: events list failed (wrapped); events are not silently dropped
//	context.Canceled / context.DeadlineExceeded: ctx done during the Table fetch
func (s *server) handleDescribe(ctx context.Context, _ *mcp.CallToolRequest, in DescribeInput) (*mcp.CallToolResult, any, error) {
	v, err := ParseVerbosity(in.Verbosity)
	if err != nil {
		return nil, nil, err
	}
	if in.Name == "" {
		return nil, nil, fmt.Errorf("%w: name is required", ErrInvalidArgument)
	}
	res, err := ResolveResource(s.cluster.Discovery(), in.Resource)
	if err != nil {
		return nil, nil, err
	}
	ns, err := ValidateScope(res, in.Namespace, false, true)
	if err != nil {
		return nil, nil, err
	}
	obj, err := fetchObject(ctx, s.cluster.Dynamic(), res, ns, in.Name)
	if err != nil {
		return nil, nil, err
	}
	doc, err := describeObject(obj, v)
	if err != nil {
		return nil, nil, err
	}
	var warnings []string
	if v == VerbosityStandard {
		warning, err := addSummary(ctx, doc, s.cluster.Tables(), res, ns, in.Name)
		if err != nil {
			return nil, nil, err
		}
		if warning != "" {
			warnings = append(warnings, warning)
		}
	}
	if v != VerbosityMinimal {
		events, err := s.describeEvents(ctx, obj, eventNamespace(res, ns), v)
		if err != nil {
			return nil, nil, err
		}
		doc["events"] = events
	}
	out, err := formatDescribe(doc, v)
	if err != nil {
		return nil, nil, err
	}
	return textResult(out, warnings...), nil, nil
}

// formatDescribe renders the describe document: full alphabetically, other
// verbosities in describeKeyOrder.
func formatDescribe(doc map[string]any, v Verbosity) (string, error) {
	if v == VerbosityFull {
		return FormatValue(doc)
	}
	return FormatOrdered(doc, describeKeyOrder)
}

// addSummary stores the summary of the object in doc under "summary". An
// unusable Table (ErrSummaryUnavailable) leaves doc unchanged and is returned
// as a warning text; a Table without columns besides Name adds nothing and
// warns of nothing. Only context errors are returned as err.
func addSummary(ctx context.Context, doc map[string]any, tables TableClient, res Resource, namespace, name string) (warning string, err error) {
	summary, err := describeSummary(ctx, tables, res, namespace, name)
	switch {
	case errors.Is(err, ErrSummaryUnavailable):
		return err.Error(), nil
	case err != nil:
		return "", err
	case len(summary) > 0:
		doc["summary"] = summary
	}
	return "", nil
}

// describeSummary fetches the Table of one object with a metadata.name field
// selector in the effective namespace and converts it with TableToSummary.
// When the Table has a Name column, the row's Name cell must equal name, which
// guards against API servers that ignore field selectors.
//
// Raises:
//
//	ctx.Err(), context.Canceled, context.DeadlineExceeded: returned unwrapped
//	  when ctx is done or the table error is a context error
//	ErrSummaryUnavailable: any other table error (wrapping the cause), any
//	  TableToSummary error, or a Name cell that differs from name
func describeSummary(ctx context.Context, tables TableClient, res Resource, namespace, name string) ([]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sel := fields.OneTermEqualSelector("metadata.name", name).String()
	table, err := tables.List(ctx, res.GVR, namespace, metav1.ListOptions{FieldSelector: sel})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: fetching table: %w", ErrSummaryUnavailable, err)
	}
	summary, err := TableToSummary(table)
	if err != nil {
		return nil, err
	}
	if got, ok := rowName(table); ok && got != name {
		return nil, fmt.Errorf("%w: table row is for %q, want %q", ErrSummaryUnavailable, got, name)
	}
	return summary, nil
}

// rowName returns the Name cell of the first row of a validated Table; ok is
// false when the Table has no Name column.
func rowName(table *metav1.Table) (name string, ok bool) {
	for i, col := range table.ColumnDefinitions {
		if strings.EqualFold(col.Name, "Name") {
			return cellString(table.Rows[0].Cells[i]), true
		}
	}
	return "", false
}

// describeObject builds the describe keys that derive from the object alone:
// object, ownerReferences and containerStatuses. object is built with
// ShapeForDescribe; the other keys come from the untrimmed obj.
func describeObject(obj *unstructured.Unstructured, v Verbosity) (map[string]any, error) {
	shaped, err := ShapeForDescribe(obj, v)
	if err != nil {
		return nil, err
	}
	doc := map[string]any{"object": shaped}
	if owners, _, _ := unstructured.NestedSlice(obj.Object, "metadata", "ownerReferences"); len(owners) > 0 {
		doc["ownerReferences"] = owners
	}
	if v != VerbosityMinimal && isPod(obj) {
		doc["containerStatuses"] = containerStatuses(obj, v)
	}
	return doc, nil
}

// isPod reports whether obj is a core v1 Pod.
func isPod(obj *unstructured.Unstructured) bool {
	return obj.GetAPIVersion() == "v1" && obj.GetKind() == "Pod"
}

// containerStatuses lists the containers of a Pod for the verbosity.
//
//	standard: podContainerSummary(ShapeObject(obj, standard)), so the merge only
//	          reads redacted data
//	full:     init container statuses followed by container statuses, complete
//	          entries
//
// Malformed (non-map) elements are skipped in both modes.
func containerStatuses(obj *unstructured.Unstructured, v Verbosity) []any {
	if v != VerbosityFull {
		shaped, err := ShapeObject(obj, v)
		if err != nil {
			return []any{}
		}
		return podContainerSummary(shaped)
	}
	out := []any{}
	for _, field := range []string{"initContainerStatuses", "containerStatuses"} {
		entries, _, _ := unstructured.NestedSlice(obj.Object, "status", field)
		for _, entry := range mapElements(entries) {
			out = append(out, entry)
		}
	}
	return out
}

// containerGroup describes one spec/status list pair of a Pod.
type containerGroup struct {
	specKey, statusKey string
	kind               string // type of its entries; "" for regular containers
}

// containerGroups are the Pod container groups in output order.
var containerGroups = []containerGroup{
	{"initContainers", "initContainerStatuses", "init"},
	{"containers", "containerStatuses", ""},
	{"ephemeralContainers", "ephemeralContainerStatuses", "ephemeral"},
}

// podContainerSummary builds the compact container list of a Pod from an
// already redacted and shaped object map (the output of ShapeObject, never the
// raw object).
//
// Groups, in order: initContainers, containers, ephemeralContainers. Within a
// group, entries follow spec order; each spec container is merged by name with
// its status. Status entries without a spec container of that name are
// appended after the spec entries of their group; non-map list elements are
// skipped.
//
// Entry keys (omitted when the source is absent or empty): name, image (status
// image, else spec image), type (init, sidecar, ephemeral; absent for regular
// containers), ready, restartCount, state, lastState, requests, limits. The
// result is never nil.
func podContainerSummary(shaped map[string]any) []any {
	out := []any{}
	for _, g := range containerGroups {
		specs := mapElements(nestedList(shaped, "spec", g.specKey))
		statuses := mapElements(nestedList(shaped, "status", g.statusKey))
		byName := make(map[string]map[string]any, len(statuses))
		for _, st := range statuses {
			byName[stringValue(st["name"])] = st
		}
		used := make(map[string]bool, len(specs))
		for _, spec := range specs {
			name := stringValue(spec["name"])
			used[name] = true
			out = append(out, containerEntry(g, spec, byName[name]))
		}
		for _, st := range statuses {
			if !used[stringValue(st["name"])] {
				out = append(out, containerEntry(g, nil, st))
			}
		}
	}
	return out
}

// containerEntry merges a container spec and status (either may be nil) into
// one compact entry of group g.
func containerEntry(g containerGroup, spec, status map[string]any) map[string]any {
	entry := map[string]any{}
	setIfPresent(entry, "name", firstOf(status["name"], spec["name"]))
	setIfPresent(entry, "image", firstOf(status["image"], spec["image"]))
	setIfPresent(entry, "type", containerType(g, spec))
	for _, k := range []string{"ready", "restartCount"} {
		if val, ok := status[k]; ok {
			entry[k] = val
		}
	}
	setIfPresent(entry, "state", describeState(status["state"]))
	setIfPresent(entry, "lastState", describeState(status["lastState"]))
	resources, _ := spec["resources"].(map[string]any)
	setIfPresent(entry, "requests", describeQuantities(resources["requests"]))
	setIfPresent(entry, "limits", describeQuantities(resources["limits"]))
	return entry
}

// containerType returns the type of an entry of group g: sidecar for an init
// container with restartPolicy Always, else the group's kind.
func containerType(g containerGroup, spec map[string]any) string {
	if g.kind == "init" && spec["restartPolicy"] == "Always" {
		return "sidecar"
	}
	return g.kind
}

// stateFields are the inner keys describeState shows, in order.
var stateFields = []string{"reason", "exitCode", "signal", "startedAt", "finishedAt"}

// describeState renders a container state or lastState map as one line.
//
// A map with exactly one key (running, waiting or terminated) whose value is a
// map becomes the key followed by " name=value" for each of reason, exitCode,
// signal, startedAt, finishedAt that is present and non-empty, in that order.
// An empty map or nil yields "". Any other shape is returned as its fmt.Sprint
// text.
func describeState(state any) string {
	if state == nil {
		return ""
	}
	m, ok := state.(map[string]any)
	if !ok {
		return fmt.Sprint(state)
	}
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, 1)
	for key := range m {
		keys = append(keys, key)
	}
	inner, isMap := m[keys[0]].(map[string]any)
	if len(keys) != 1 || !isMap {
		return fmt.Sprint(state)
	}
	parts := []string{keys[0]}
	for _, f := range stateFields {
		if v, present := inner[f]; present && fmt.Sprint(v) != "" {
			parts = append(parts, fmt.Sprintf("%s=%v", f, v))
		}
	}
	return strings.Join(parts, " ")
}

// describeQuantities renders a resources.requests or resources.limits map as
// "name=value" pairs joined by single spaces, sorted by resource name; each
// value is rendered by formatQuantity. nil or an empty map yields "".
func describeQuantities(quantities any) string {
	m, _ := quantities.(map[string]any)
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	pairs := make([]string, len(names))
	for i, name := range names {
		pairs[i] = name + "=" + formatQuantity(name, m[name])
	}
	return strings.Join(pairs, " ")
}

// nestedList returns the list at obj[section][key], or nil.
func nestedList(obj map[string]any, section, key string) []any {
	m, _ := obj[section].(map[string]any)
	list, _ := m[key].([]any)
	return list
}

// mapElements returns the map elements of list, skipping other elements.
func mapElements(list []any) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// stringValue returns v when it is a string, else "".
func stringValue(v any) string {
	s, _ := v.(string)
	return s
}

// firstOf returns the first non-empty string among values, else "".
func firstOf(values ...any) string {
	for _, v := range values {
		if s := stringValue(v); s != "" {
			return s
		}
	}
	return ""
}

// setIfPresent sets m[key] = value unless value is "".
func setIfPresent(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

// eventNamespace returns the namespace holding the events of an object.
func eventNamespace(res Resource, namespace string) string {
	if res.Namespaced {
		return namespace
	}
	return clusterScopedEventNamespace
}

// describeEvents lists the events of obj in the namespace, oldest first, and
// renders them for the verbosity. The result is never nil.
func (s *server) describeEvents(ctx context.Context, obj *unstructured.Unstructured, namespace string, v Verbosity) ([]any, error) {
	list, err := s.cluster.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{FieldSelector: eventFieldSelector(obj)})
	if err != nil {
		return nil, fmt.Errorf("listing events for %s %q: %w", obj.GetKind(), obj.GetName(), err)
	}
	out := []any{}
	if v != VerbosityFull {
		groups := collapseEvents(list.Items)
		if len(groups) > MaxDescribeEvents {
			groups = groups[len(groups)-MaxDescribeEvents:]
		}
		for _, g := range groups {
			out = append(out, groupEntry(g))
		}
		return out, nil
	}
	for _, e := range newestEvents(list.Items, MaxDescribeEvents) {
		entry, err := eventEntry(e, v)
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, nil
}

// eventFieldSelector selects the events whose involvedObject is obj. Empty
// namespace and uid are left out of the selector.
func eventFieldSelector(obj *unstructured.Unstructured) string {
	set := fields.Set{
		"involvedObject.kind": obj.GetKind(),
		"involvedObject.name": obj.GetName(),
	}
	if ns := obj.GetNamespace(); ns != "" {
		set["involvedObject.namespace"] = ns
	}
	if uid := string(obj.GetUID()); uid != "" {
		set["involvedObject.uid"] = uid
	}
	return set.AsSelector().String()
}

// eventTime is the most recent time an event is known for: lastTimestamp,
// else eventTime, else creationTimestamp.
func eventTime(e *corev1.Event) time.Time {
	switch {
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	default:
		return e.CreationTimestamp.Time
	}
}

// newestEvents returns a copy of items ordered by eventTime ascending, cut to
// the newest max entries.
func newestEvents(items []corev1.Event, max int) []corev1.Event {
	sorted := append([]corev1.Event(nil), items...)
	sort.SliceStable(sorted, func(i, j int) bool { return eventTime(&sorted[i]).Before(eventTime(&sorted[j])) })
	if len(sorted) > max {
		sorted = sorted[len(sorted)-max:]
	}
	return sorted
}

// eventEntry renders one event: the summary fields at standard, the complete
// object at full.
func eventEntry(e corev1.Event, v Verbosity) (map[string]any, error) {
	if v == VerbosityFull {
		raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&e)
		if err != nil {
			return nil, fmt.Errorf("converting event %q: %w", e.Name, err)
		}
		u := &unstructured.Unstructured{Object: raw}
		u.SetAPIVersion("v1")
		u.SetKind("Event")
		return ShapeObject(u, VerbosityFull)
	}
	return groupEntry(collapseEvents([]corev1.Event{e})[0]), nil
}
