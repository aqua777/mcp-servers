package k8s

import (
	"context"
	"fmt"
	"sort"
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
// Raises:
//
//	ErrInvalidVerbosity, ErrUnknownResource, ErrAmbiguousResource, ErrScope: as get
//	ErrInvalidArgument: Name empty
//	error: object GET failed (NotFound etc.), wrapped
//	error: events list failed (wrapped); events are not silently dropped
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
	return textResult(out), nil, nil
}

// describeObject builds the describe keys that derive from the object alone:
// object, ownerReferences and containerStatuses.
func describeObject(obj *unstructured.Unstructured, v Verbosity) (map[string]any, error) {
	shaped, err := ShapeObject(obj, v)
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
