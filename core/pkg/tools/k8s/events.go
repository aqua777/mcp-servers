package k8s

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// eventFieldSelector builds the server-side field selector for f.
func eventFieldSelector(f EventFilter) string {
	var parts []string
	if f.ObjectKind != "" && f.ObjectName != "" {
		parts = append(parts, "involvedObject.kind="+f.ObjectKind, "involvedObject.name="+f.ObjectName)
	}
	if f.WarningsOnly {
		parts = append(parts, "type="+corev1.EventTypeWarning)
	}
	return strings.Join(parts, ",")
}

// eventTime returns the most recent timestamp an event carries: lastTimestamp,
// else eventTime (events.k8s.io style), else firstTimestamp, else creation time.
func eventTime(e *corev1.Event) time.Time {
	for _, t := range []time.Time{e.LastTimestamp.Time, e.EventTime.Time, e.FirstTimestamp.Time} {
		if !t.IsZero() {
			return t
		}
	}
	return e.CreationTimestamp.Time
}

// sortEvents orders events by eventTime ascending (oldest first).
func sortEvents(events []corev1.Event) {
	sort.SliceStable(events, func(i, j int) bool {
		return eventTime(&events[i]).Before(eventTime(&events[j]))
	})
}

// Events lists events matching the filter, sorted by last timestamp ascending.
func (c *kubeCluster) Events(ctx context.Context, f EventFilter) ([]corev1.Event, error) {
	ns, err := c.authorizeScope(GetRequest{Resource: APIResource{Namespaced: true}, Namespace: f.Namespace, AllNamespaces: f.AllNamespaces})
	if err != nil {
		return nil, err
	}
	cs := c.current()
	list, err := cs.typed.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: eventFieldSelector(f)})
	if err != nil {
		return nil, toAPIError(cs.info, err, "list", "events", ns)
	}
	sortEvents(list.Items)
	return list.Items, nil
}

// eventsArgs are the k8s_get_events tool arguments.
type eventsArgs struct {
	Namespace     string `json:"namespace"`
	AllNamespaces bool   `json:"all_namespaces"`
	ObjectKind    string `json:"object_kind"`
	ObjectName    string `json:"object_name"`
	WarningsOnly  bool   `json:"warnings_only"`
	Limit         int    `json:"limit"`
	GroupBy       string `json:"group_by"`
	Format        string `json:"format"`
}

// eventsTool describes k8s_get_events.
func eventsTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        ToolGetEvents,
		Description: "Lists the newest cluster events (default 100) oldest to newest, optionally for one object (object_kind with object_name) or only Warnings. Without an object, events are grouped by type, reason and message with counts, first and last seen, most frequent first; use group_by=none for the plain timeline.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"namespace":      map[string]any{"type": "string", "description": "Namespace; defaults to the context namespace"},
				"all_namespaces": map[string]any{"type": "boolean", "description": "List events across all namespaces"},
				"object_kind":    map[string]any{"type": "string", "description": "Kind of the involved object, e.g. pod; requires object_name"},
				"object_name":    map[string]any{"type": "string", "description": "Name of the involved object; requires object_kind"},
				"warnings_only":  map[string]any{"type": "boolean", "description": "Only events of type Warning"},
				"limit":          map[string]any{"type": "integer", "minimum": 0, "description": "Keep only the newest N events (groups: the N most frequent); default 100, 0 means the default"},
				"group_by":       map[string]any{"type": "string", "enum": []string{groupByNone, groupByMessage}, "description": "message groups identical events (default without an object); none lists every event (default with an object)"},
				"format":         formatProperty(),
			},
		},
	}
}

func (ks *k8sServer) handleGetEvents(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cur := ks.cluster.Current()
	var args eventsArgs
	if err := decodeArgs(req.Params.Arguments, &args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	if err := validateEventsArgs(args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	format, err := ks.fmt.resolveFormat(args.Format)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	filter := EventFilter{
		Namespace: args.Namespace, AllNamespaces: args.AllNamespaces,
		ObjectName: args.ObjectName, WarningsOnly: args.WarningsOnly,
	}
	if args.ObjectKind != "" {
		res, err := ks.cluster.ResolveKind(ctx, args.ObjectKind)
		if err != nil {
			return ks.fmt.fail(cur, err), nil
		}
		filter.ObjectKind = res.Kind
	}
	events, err := ks.cluster.Events(ctx, filter)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	ns := args.Namespace
	if ns == "" && !args.AllNamespaces {
		ns = cur.Namespace
	}
	limit := args.Limit
	if limit == 0 {
		limit = defaultEventLimit
	}
	groupBy := args.GroupBy
	if groupBy == "" {
		groupBy = groupByMessage
		if args.ObjectName != "" {
			groupBy = groupByNone
		}
	}
	if groupBy == groupByMessage {
		groups := groupEvents(events)
		omitted := max(len(groups)-limit, 0)
		groups = groups[:len(groups)-omitted]
		text := renderEventGroups(groups)
		if omitted > 0 {
			text += fmt.Sprintf("\n[%d less frequent groups omitted; raise limit]", omitted)
		}
		return ks.respond(format, cur, ns, text, groups), nil
	}
	kept, omitted := newestEvents(events, limit)
	text := renderEvents(kept)
	if omitted > 0 {
		text = fmt.Sprintf("[%d older events omitted; raise limit]\n", omitted) + text
	}
	return ks.respond(format, cur, ns, text, toEventEntries(kept)), nil
}
