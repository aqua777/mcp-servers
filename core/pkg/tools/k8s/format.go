package k8s

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
	Verb      string `json:"verb"`
	Resource  string `json:"resource"`
	Namespace string `json:"namespace"`
	Context   string `json:"context"`
	Server    string `json:"server"`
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
		return "", fmt.Errorf("invalid format %q: must be %q or %q", perCall, formatText, formatJSON)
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

// ok wraps a successful result: text mode prepends header and applies the
// non-log byte cap through truncateRecords; JSON mode returns an object with
// `context`, `cluster`, `namespace` and `data` fields.
func (f *formatter) ok(format string, ci ContextInfo, namespace string, text string, data any) (*mcp.CallToolResult, error) {
	if format == formatJSON {
		body, err := json.MarshalIndent(okEnvelope{Context: ci.Name, Cluster: ci.Cluster, Namespace: namespace, Data: data}, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("encoding JSON result: %w", err)
		}
		return textResult(string(body), false), nil
	}
	body, _, _ := truncateRecords(strings.Split(text, "\n"), f.maxBytes)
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

// renderTable renders a Table as aligned columns, preceded by a continuation
// line when more results exist so truncation cannot hide the token.
func renderTable(t *Table) string {
	header := make([]string, len(t.Columns))
	for i, col := range t.Columns {
		header[i] = strings.ToUpper(col.Name)
	}
	rows := [][]string{header}
	for _, row := range t.Rows {
		cells := make([]string, len(row.Cells))
		for i, cell := range row.Cells {
			cells[i] = fmt.Sprint(cell)
		}
		rows = append(rows, cells)
	}
	text := alignRows(rows)
	if t.Continue == "" {
		return text
	}
	line := "continue: " + t.Continue
	if t.RemainingItem != nil {
		line += fmt.Sprintf("  remaining: %d", *t.RemainingItem)
	}
	return line + "\n" + text
}
