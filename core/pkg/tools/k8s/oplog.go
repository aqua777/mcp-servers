package k8s

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Operation log status values.
const (
	opStatusOK   = "OK"
	opStatusFail = "FAIL"
)

// opLogTimeFormat is the UTC timestamp layout of an operation log line.
const opLogTimeFormat = "2006-01-02T15:04:05.000Z"

// scopeAll is logged as the namespace of a request spanning all namespaces;
// scopeNone is logged when the request names no namespace (cluster-scoped
// resources and discovery tools).
const (
	scopeAll  = "ALL"
	scopeNone = "-"
)

// OperationLog writes one logfmt line per tool call through a Logger. It is
// safe for concurrent use and is shared by all MCP sessions of a process.
type OperationLog struct {
	logger *Logger
	now    func() time.Time
}

// NewOperationLog returns an OperationLog that writes through logger.
func NewOperationLog(logger *Logger) *OperationLog {
	return &OperationLog{logger: logger, now: time.Now}
}

// Middleware returns a receiving middleware that logs every tools/call
// request after it completes. Other MCP methods pass through unlogged.
//
// A line has the form
//
//	ts=<UTC RFC3339 ms> level=<INFO|WARN> op=<tool> namespace=<ns|ALL|-> [resource=...] [name=...]
//	  [<search parameters>] verbosity=<v> duration=<d> status=OK|FAIL [error="..."]
//
// ts is the time the request was received; duration runs until the handler
// returned its result. level is INFO for a successful call and WARN for a failed
// one. status is FAIL when the handler returned an error or a
// result with IsError set; error then carries the message.
func (l *OperationLog) Middleware() mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.(*mcp.CallToolRequest)
			if method != "tools/call" || !ok || call.Params == nil {
				return next(ctx, method, req)
			}
			start := l.now()
			res, err := next(ctx, method, req)
			l.logger.write(formatOperation(start, l.now().Sub(start), call.Params.Name, call.Params.Arguments, outcomeError(res, err)))
			return res, err
		}
	}
}

// outcomeError returns the failure message of a tool call, or "" when the call
// succeeded.
func outcomeError(res mcp.Result, err error) string {
	if err != nil {
		return err.Error()
	}
	call, ok := res.(*mcp.CallToolResult)
	if !ok || call == nil || !call.IsError {
		return ""
	}
	for _, c := range call.Content {
		if text, ok := c.(*mcp.TextContent); ok && text.Text != "" {
			return text.Text
		}
	}
	return "tool returned an error"
}

// opArgs is the subset of tool arguments that is logged. Unknown arguments are
// ignored; argument values are never secrets (Secret contents are not tool
// inputs).
type opArgs struct {
	Namespace     string   `json:"namespace"`
	AllNamespaces bool     `json:"allNamespaces"`
	Resource      string   `json:"resource"`
	Name          string   `json:"name"`
	Pod           string   `json:"pod"`
	Container     string   `json:"container"`
	LabelSelector string   `json:"labelSelector"`
	FieldSelector string   `json:"fieldSelector"`
	APIGroup      string   `json:"apiGroup"`
	Namespaced    *bool    `json:"namespaced"`
	Verbs         []string `json:"verbs"`
	FieldPath     string   `json:"fieldPath"`
	Limit         int      `json:"limit"`
	TailLines     int      `json:"tailLines"`
	SinceSeconds  int      `json:"sinceSeconds"`
	Previous      bool     `json:"previous"`
	Timestamps    bool     `json:"timestamps"`
	Verbosity     string   `json:"verbosity"`
}

// opField is one key=value pair of a log line.
type opField struct{ key, value string }

// formatOperation renders one operation log line (without trailing newline).
// Arguments that cannot be decoded are omitted; the call itself is still logged.
func formatOperation(start time.Time, elapsed time.Duration, tool string, rawArgs json.RawMessage, failure string) string {
	var a opArgs
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &a)
	}
	level := LevelInfo
	if failure != "" {
		level = LevelWarn
	}
	fields := []opField{
		{"ts", start.UTC().Format(opLogTimeFormat)},
		{"level", string(level)},
		{"op", tool},
		{"namespace", namespaceScope(a)},
	}
	fields = append(fields, argumentFields(tool, a)...)
	fields = append(fields,
		opField{"duration", elapsed.Round(time.Microsecond).String()},
	)
	if failure == "" {
		fields = append(fields, opField{"status", opStatusOK})
	} else {
		fields = append(fields, opField{"status", opStatusFail}, opField{"error", failure})
	}
	return joinFields(fields)
}

// namespaceScope returns ALL, the namespace, or "-".
func namespaceScope(a opArgs) string {
	switch {
	case a.AllNamespaces:
		return scopeAll
	case a.Namespace != "":
		return a.Namespace
	default:
		return scopeNone
	}
}

// argumentFields returns the non-empty descriptive arguments of a call in a
// stable order: target (resource, name, container), search parameters, then
// verbosity.
func argumentFields(tool string, a opArgs) []opField {
	var f []opField
	add := func(key, value string) {
		if value != "" {
			f = append(f, opField{key, value})
		}
	}
	if tool == ToolLogs {
		add("resource", "pod")
		add("name", a.Pod)
		add("container", a.Container)
	} else {
		add("resource", a.Resource)
		add("name", a.Name)
	}
	add("labelSelector", a.LabelSelector)
	add("fieldSelector", a.FieldSelector)
	add("apiGroup", a.APIGroup)
	if a.Namespaced != nil {
		add("namespaced", strconv.FormatBool(*a.Namespaced))
	}
	add("verbs", strings.Join(a.Verbs, ","))
	add("fieldPath", a.FieldPath)
	if a.Limit > 0 {
		add("limit", strconv.Itoa(a.Limit))
	}
	if a.TailLines > 0 {
		add("tailLines", strconv.Itoa(a.TailLines))
	}
	if a.SinceSeconds > 0 {
		add("sinceSeconds", strconv.Itoa(a.SinceSeconds))
	}
	if a.Previous {
		add("previous", "true")
	}
	if a.Timestamps {
		add("timestamps", "true")
	}
	add("verbosity", a.Verbosity)
	return f
}

// joinFields renders fields as logfmt, quoting values that need it.
func joinFields(fields []opField) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = f.key + "=" + quoteIfNeeded(f.value)
	}
	return strings.Join(parts, " ")
}

// quoteIfNeeded quotes v when it is empty, is not valid UTF-8, or contains
// whitespace (including Unicode line separators), '"', '=' or any character
// that is not printable (control characters, DEL, U+0085, U+2028), so every
// log line stays on one line.
func quoteIfNeeded(v string) string {
	if v == "" || !utf8.ValidString(v) || strings.ContainsFunc(v, needsQuoting) {
		return strconv.Quote(v)
	}
	return v
}

// needsQuoting reports whether r forces a logfmt value to be quoted.
func needsQuoting(r rune) bool {
	return r == '"' || r == '=' || unicode.IsSpace(r) || !unicode.IsPrint(r)
}
