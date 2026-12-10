package k8s

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
)

// formatter renders tool results in text or JSON and owns the context header,
// truncation and structured errors.
type formatter struct {
	format   string
	aiMode   bool
	maxBytes int
}

// okEnvelope is the JSON shape of every successful response.
type okEnvelope struct {
	Context   string `json:"context"`
	Cluster   string `json:"cluster"`
	Namespace string `json:"namespace"`
	Data      any    `json:"data"`
}

// errorBody is the JSON shape of a structured error.
type errorBody struct {
	Reason    string `json:"reason"`
	Message   string `json:"message"`
	Verb      string `json:"verb,omitempty"`
	Resource  string `json:"resource,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Context   string `json:"context,omitempty"`
	Server    string `json:"server,omitempty"`
}

// newFormatter returns a formatter using opts.OutputFormat / opts.AIMode as the
// default and opts.MaxOutputBytes as the non-log cap. opts must have passed
// through normalizeOptions.
func newFormatter(opts Options) *formatter {
	return &formatter{format: defaultFormat(opts), aiMode: opts.AIMode, maxBytes: opts.MaxOutputBytes}
}

// resolveFormat returns the effective format for one call.
//
// Args:   perCall: the tool's `format` argument ("" = use server default).
// Errors: perCall not in {"", "text", "json"}.
func (f *formatter) resolveFormat(perCall string) (string, error) {
	if perCall == "" {
		return f.format, nil
	}
	if !isValidFormat(perCall) {
		return "", invalidArgument(fmt.Errorf("invalid format %q: must be %q or %q", perCall, formatText, formatJSON))
	}
	return perCall, nil
}

// header returns the first line of every text response, e.g.
// `context: prod  cluster: prod  namespace: payments`. The namespace part is
// omitted when namespace is empty.
func (f *formatter) header(ci ContextInfo, namespace string) string {
	h := fmt.Sprintf("context: %s  cluster: %s", ci.Name, ci.Cluster)
	if namespace != "" {
		h += "  namespace: " + namespace
	}
	return h
}

// noLimit disables the non-log byte cap for payloads bounded elsewhere.
const noLimit = math.MaxInt

// ok wraps a successful result: text mode prepends header and applies the
// non-log byte cap through truncateRecords; JSON mode returns an object with
// `context`, `cluster`, `namespace` and `data` fields.
func (f *formatter) ok(format string, ci ContextInfo, namespace string, text string, data any) (*mcp.CallToolResult, error) {
	return f.okLimit(format, ci, namespace, text, data, f.maxBytes)
}

// okLimit is ok with an explicit byte cap for the text body.
func (f *formatter) okLimit(format string, ci ContextInfo, namespace string, text string, data any, limit int) (*mcp.CallToolResult, error) {
	if format == formatJSON {
		body, err := json.MarshalIndent(okEnvelope{Context: ci.Name, Cluster: ci.Cluster, Namespace: namespace, Data: data}, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("encoding JSON result: %w", err)
		}
		return textResult(string(body), false), nil
	}
	body, _, _ := truncateRecords(strings.Split(text, "\n"), limit)
	return textResult(f.header(ci, namespace)+"\n"+body, false), nil
}

// fail converts err into a tool error result. In AIMode (or JSON format) the
// error is structured; otherwise a single readable line.
func (f *formatter) fail(ci ContextInfo, err error) *mcp.CallToolResult {
	err = withActiveContext(ci, err)
	eb := toErrorBody(ci, err)
	if !f.aiMode && f.format != formatJSON {
		return textResult("error: "+errorLine(eb, err), true)
	}
	body, _ := json.MarshalIndent(map[string]errorBody{"error": eb}, "", "  ")
	return textResult(string(body), true)
}

// withActiveContext returns err, or a copy of its *APIError with an empty
// Context set to the active context.
func withActiveContext(ci ContextInfo, err error) error {
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Context == "" {
		filled := *apiErr
		filled.Context = ci.Name
		return &filled
	}
	return err
}

// toErrorBody maps err to the structured error shape, defaulting the context
// to the active one.
func toErrorBody(ci ContextInfo, err error) errorBody {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		eb := errorBody{
			Reason: apiErr.Reason, Message: apiErr.Message, Verb: apiErr.Verb,
			Resource: apiErr.Resource, Namespace: apiErr.Namespace,
			Context: apiErr.Context, Server: apiErr.Server,
		}
		return eb
	}
	return errorBody{Reason: "Error", Message: err.Error(), Context: ci.Name}
}

// errorLine renders the text-mode error line.
func errorLine(eb errorBody, err error) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		if apiErr.Reason == reasonInvalidArgument {
			return apiErr.Reason + ": " + apiErr.Message
		}
		return apiErr.Error()
	}
	return eb.Message
}

// textResult builds a single-text-content tool result.
func textResult(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: isError}
}

// truncateRecords joins records with newlines up to limit bytes, cutting at a
// record boundary and appending a marker that states how many records and bytes
// were omitted. If everything fits, no marker is added.
func truncateRecords(records []string, limit int) (text string, omittedRecords, omittedBytes int) {
	total := len(strings.Join(records, "\n"))
	if total <= limit {
		return strings.Join(records, "\n"), 0, 0
	}
	kept, size := 0, 0
	for _, r := range records {
		next := size + len(r)
		if kept > 0 {
			next++
		}
		if next > limit {
			break
		}
		size = next
		kept++
	}
	omittedRecords = len(records) - kept
	omittedBytes = total - size
	marker := fmt.Sprintf("[truncated: %d records, %d bytes omitted]", omittedRecords, omittedBytes)
	text = strings.Join(records[:kept], "\n")
	if kept > 0 {
		text += "\n"
	}
	return text + marker, omittedRecords, omittedBytes
}

// alignRows renders rows as left-aligned columns separated by two spaces.
func alignRows(rows [][]string) string {
	widths := map[int]int{}
	for _, row := range rows {
		for i, cell := range row {
			widths[i] = max(widths[i], len(cell))
		}
	}
	lines := make([]string, len(rows))
	for r, row := range rows {
		var sb strings.Builder
		for i, cell := range row {
			if i > 0 {
				sb.WriteString("  ")
			}
			sb.WriteString(cell)
			if i < len(row)-1 {
				sb.WriteString(strings.Repeat(" ", widths[i]-len(cell)))
			}
		}
		lines[r] = sb.String()
	}
	return strings.Join(lines, "\n")
}

// renderTable renders a Table as a tab-separated table. Summary mode shows
// only priority-0 columns (kubectl's default); wide mode shows all. All-"<none>"
// columns are dropped either way. A continuation line precedes the table when
// more results exist so truncation cannot hide the token.
func renderTable(t *Table, wide bool) string {
	rows, notes := compactTable(t, wide)
	text := tsvRows(rows)
	if len(notes) > 0 {
		text += "\n(" + strings.Join(notes, "; ") + ")"
	}
	if t.Continue == "" {
		return text
	}
	line := "continue: " + t.Continue
	if t.RemainingItem != nil {
		line += fmt.Sprintf("  remaining: %d", *t.RemainingItem)
	}
	return line + "\n" + text
}

// eventEntry is the compact event view shown to the model.
type eventEntry struct {
	Time    string `json:"time"`
	Type    string `json:"type"`
	Reason  string `json:"reason"`
	Object  string `json:"object"`
	Count   int32  `json:"count"`
	Message string `json:"message"`
}

// toEventEntries converts events into their compact view, keeping order.
func toEventEntries(events []corev1.Event) []eventEntry {
	out := make([]eventEntry, len(events))
	for i := range events {
		e := &events[i]
		out[i] = eventEntry{
			Time: eventTime(e).UTC().Format(time.RFC3339), Type: e.Type, Reason: e.Reason,
			Object: e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name, Count: max(e.Count, 1), Message: e.Message,
		}
	}
	return out
}

// renderEvents renders events as a tab-separated table, oldest first.
func renderEvents(events []corev1.Event) string {
	if len(events) == 0 {
		return "no events found"
	}
	rows := [][]string{{"LAST SEEN", "TYPE", "REASON", "OBJECT", "COUNT", "MESSAGE"}}
	for _, e := range toEventEntries(events) {
		rows = append(rows, []string{e.Time, e.Type, e.Reason, e.Object, fmt.Sprint(e.Count), e.Message})
	}
	return tsvRows(rows)
}

// renderLogs renders one container's log text. A marker precedes it when older
// output was dropped or when the container restarted (and the previous
// instance was not requested); empty output is stated, with the window used.
// With grepped set, the truncation marker says only the newest lines were scanned.
func renderLogs(r LogResult, previous, grepped bool, window string) string {
	var parts []string
	if r.Restarts > 0 && !previous {
		note := fmt.Sprintf("[container restarted %d times", r.Restarts)
		if r.LastTermination != "" {
			note += "; last termination: " + r.LastTermination
		}
		parts = append(parts, note+"; use previous=true for the earlier instance]")
	}
	if r.Truncated {
		marker := "[truncated: %d bytes of older log output omitted]"
		if grepped {
			marker = "[grep scanned only the newest lines; %d bytes of older output not scanned]"
		}
		parts = append(parts, fmt.Sprintf(marker, r.OmittedBytes))
	}
	if r.Text == "" {
		parts = append(parts, "(no log output "+window+")")
		return strings.Join(parts, "\n")
	}
	parts = append(parts, r.Text)
	return strings.Join(parts, "\n")
}

// renderMetrics renders usage for target in millicores and MiB: per container
// for pods, per node for nodes.
func renderMetrics(target string, r *MetricsResult) string {
	const mib = 1024 * 1024
	if target == targetNodes {
		rows := [][]string{{"NAME", "CPU", "MEMORY"}}
		for _, n := range r.Nodes {
			rows = append(rows, []string{n.Name, fmt.Sprintf("%dm", n.CPUMilli), fmt.Sprintf("%dMi", n.MemoryBytes/mib)})
		}
		return alignRows(rows)
	}
	rows := [][]string{{"NAMESPACE", "POD", "CONTAINER", "CPU", "MEMORY"}}
	for _, p := range r.Pods {
		for _, c := range p.Containers {
			rows = append(rows, []string{p.Namespace, p.Name, c.Name, fmt.Sprintf("%dm", c.CPUMilli), fmt.Sprintf("%dMi", c.MemoryBytes/mib)})
		}
	}
	return alignRows(rows)
}

// renderRollout renders a rollout verdict, counts and conditions.
func renderRollout(st RolloutStatus) string {
	verdict := st.Verdict
	if st.Reason != "" {
		verdict += " (" + st.Reason + ")"
	}
	lines := []string{
		fmt.Sprintf("%s/%s: %s", st.Kind, st.Name, verdict),
		fmt.Sprintf("desired: %d  updated: %d  ready: %d  available: %d", st.Desired, st.Updated, st.Ready, st.Available),
	}
	for _, c := range st.Conditions {
		lines = append(lines, fmt.Sprintf("condition %s=%s reason=%s: %s", c.Type, c.Status, c.Reason, c.Message))
	}
	return strings.Join(lines, "\n")
}

// renderChildren renders the owned-object tree, two spaces per level.
func renderChildren(nodes []childNode, depth int) []string {
	var lines []string
	for _, n := range nodes {
		lines = append(lines, strings.Repeat("  ", depth)+n.Kind+"/"+n.Name)
		lines = append(lines, renderChildren(n.Children, depth+1)...)
	}
	return lines
}

// renderDescribe joins the object body, events and (when present) children.
// ReplicaSets without pods are summarised in one line.
func renderDescribe(object string, events []corev1.Event, children []childNode) string {
	text := object + "\n\nEvents:\n" + renderDescribeEvents(events)
	children, empty := collapseEmptyReplicaSets(children)
	lines := renderChildren(children, 1)
	if empty > 0 {
		lines = append(lines, fmt.Sprintf("  +%d ReplicaSets with no pods", empty))
	}
	if len(lines) == 0 {
		return text
	}
	return text + "\n\nChildren:\n" + strings.Join(lines, "\n")
}
