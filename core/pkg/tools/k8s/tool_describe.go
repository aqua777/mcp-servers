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
	Namespace string `json:"namespace,omitempty" jsonschema:"Namespace (required for namespaced resources)"`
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
//	containerStatuses: Pods only; init container statuses first. name, ready,
//	                   restartCount, state, image and lastState; full embeds the
//	                   complete status entries
//	events:            events whose involvedObject matches the object (kind,
//	                   name, namespace, uid), oldest first, newest
//	                   MaxDescribeEvents kept. Cluster-scoped objects read events
//	                   from namespace "default". standard: type, reason,
//	                   message, count, lastTimestamp; full: complete events
//
// minimal emits object and ownerReferences only.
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
	out, err := FormatValue(doc)
	if err != nil {
		return nil, nil, err
	}
	return textResult(out, warnings...), nil, nil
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

// containerStatuses lists the init container statuses followed by the
// container statuses of a Pod, projected for the verbosity.
func containerStatuses(obj *unstructured.Unstructured, v Verbosity) []any {
	out := []any{}
	for _, field := range []string{"initContainerStatuses", "containerStatuses"} {
		entries, _, _ := unstructured.NestedSlice(obj.Object, "status", field)
		for _, e := range entries {
			entry, ok := e.(map[string]any)
			if !ok {
				continue
			}
			out = append(out, projectStatus(entry, v))
		}
	}
	return out
}

// statusKeys are the container status fields kept below full verbosity.
var statusKeys = []string{"name", "ready", "restartCount", "state", "image", "lastState"}

// projectStatus keeps the standard fields of a container status; full keeps
// the entry unchanged.
func projectStatus(entry map[string]any, v Verbosity) map[string]any {
	if v == VerbosityFull {
		return entry
	}
	out := make(map[string]any, len(statusKeys))
	for _, k := range statusKeys {
		if val, ok := entry[k]; ok {
			out[k] = val
		}
	}
	return out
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
	entry := map[string]any{
		"type":    e.Type,
		"reason":  e.Reason,
		"message": e.Message,
		"count":   e.Count,
	}
	if !e.LastTimestamp.IsZero() {
		entry["lastTimestamp"] = e.LastTimestamp.UTC().Format(time.RFC3339)
	}
	return entry, nil
}
