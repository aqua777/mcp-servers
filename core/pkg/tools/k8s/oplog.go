package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	opLogMessage      = "k8s operation"
	methodToolsCall   = "tools/call"
	maxLoggedValue    = 256
	truncationSuffix  = "...(truncated)"
	redactedValue     = "***"
	redactedSet       = "(" + redactedValue + ")"
	sessionTagHexSize = 8
)

// argKind is the JSON type an allow-listed argument must have.
type argKind int

const (
	argString argKind = iota
	argSelector
	argBool
	argInt
)

// loggedArg maps one tool argument to the log attribute that carries it.
type loggedArg struct {
	arg  string
	attr string
	kind argKind
}

// sameName builds allow-list entries whose attribute name equals the argument name.
func sameName(kind argKind, names ...string) []loggedArg {
	out := make([]loggedArg, len(names))
	for i, n := range names {
		out[i] = loggedArg{arg: n, attr: n, kind: kind}
	}
	return out
}

// concatArgs joins allow-list fragments in order.
func concatArgs(parts ...[]loggedArg) []loggedArg {
	var out []loggedArg
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// loggedArgs is the per-tool allow-list; an argument not listed here is never
// logged. The order of each entry is the order of the log attributes.
var loggedArgs = map[string][]loggedArg{
	ToolUseContext: {{arg: "name", attr: "target_context", kind: argString}},
	ToolAPIResources: concatArgs(
		sameName(argString, "api_group", "name_contains"),
		sameName(argBool, "namespaced")),
	ToolGetResources: concatArgs(
		sameName(argString, "kind", "name", "namespace"),
		sameName(argBool, "all_namespaces"),
		sameName(argSelector, "label_selector", "field_selector"),
		sameName(argInt, "limit"),
		sameName(argString, "output")),
	ToolDescribe: concatArgs(
		sameName(argString, "kind", "name", "namespace", "output"),
		sameName(argInt, "node_pods")),
	ToolGetLogs: concatArgs(
		sameName(argString, "pod", "workload", "namespace", "container"),
		sameName(argSelector, "label_selector"),
		sameName(argBool, "all_containers", "previous", "timestamps"),
		sameName(argInt, "tail_lines", "max_pods", "max_line_bytes"),
		sameName(argString, "since")),
	ToolGetEvents: concatArgs(
		sameName(argString, "namespace"),
		sameName(argBool, "all_namespaces"),
		sameName(argString, "object_kind", "object_name", "group_by"),
		sameName(argBool, "warnings_only"),
		sameName(argInt, "limit")),
	ToolTop: concatArgs(
		sameName(argString, "target", "namespace", "sort_by"),
		sameName(argBool, "all_namespaces", "containers"),
		sameName(argSelector, "label_selector"),
		sameName(argInt, "limit")),
	ToolRolloutStatus: sameName(argString, "kind", "name", "namespace"),
	ToolServiceCheck:  sameName(argString, "service", "namespace"),
}

// secretKeyParts are the lower-case fragments that mark a selector key as secret-bearing.
var secretKeyParts = []string{
	"password", "passwd", "secret", "token", "credential",
	"apikey", "api-key", "api_key", "privatekey", "private-key", "auth",
}

var (
	// setRequirement matches "key in (...)" and "key notin (...)".
	setRequirement = regexp.MustCompile(`^([^\s=!(]+\s+(?:in|notin)\s*)\(.*\)\s*$`)
	// openSetRequirement matches a set requirement that is not terminated by
	// a closing parenthesis, e.g. "key in (a,b".
	openSetRequirement = regexp.MustCompile(`^([^\s=!(]+\s+(?:in|notin)\s*)\(`)
	// valueRequirement matches "key=value", "key==value" and "key!=value".
	valueRequirement = regexp.MustCompile(`^([^=!]*?)(==|!=|=)(.*)$`)
)

// operationLog returns a receiving middleware that logs every "tools/call".
//
// The logger is the destination and is never nil (the caller registers the
// middleware only when a logger is configured). The cluster is used to read
// the active context name at the start of the call (Current().Name); only the
// name is ever read, never the server URL or user.
//
// It returns a mcp.Middleware. Methods other than "tools/call" pass through
// untouched and unlogged.
//
// For "tools/call" it reads the context name, calls next, then writes one
// record (message "k8s operation") with attributes session, tool, context,
// the allow-listed arguments, outcome and duration. Level is INFO for ok and
// WARN for error. The request and the result and error of next are never
// modified.
func operationLog(logger *slog.Logger, cluster Cluster) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != methodToolsCall {
				return next(ctx, method, req)
			}
			return logToolCall(ctx, logger, cluster, next, method, req)
		}
	}
}

// logToolCall runs next for a tools/call request and writes its record.
func logToolCall(ctx context.Context, logger *slog.Logger, cluster Cluster, next mcp.MethodHandler, method string, req mcp.Request) (mcp.Result, error) {
	contextName := cluster.Current().Name
	start := time.Now()
	res, err := next(ctx, method, req)
	failed := callFailed(res, err)
	logger.LogAttrs(ctx, outcomeLevel(failed), opLogMessage,
		callAttrs(req, contextName, failed, time.Since(start))...)
	return res, err
}

// callFailed reports whether a tools/call ended in an error, either returned
// or carried as a CallToolResult with IsError set.
func callFailed(res mcp.Result, err error) bool {
	if err != nil {
		return true
	}
	ctr, ok := res.(*mcp.CallToolResult)
	return ok && ctr != nil && ctr.IsError
}

// outcomeLevel maps a failure flag to the record level.
func outcomeLevel(failed bool) slog.Level {
	if failed {
		return slog.LevelWarn
	}
	return slog.LevelInfo
}

// outcomeText maps a failure flag to the outcome attribute value.
func outcomeText(failed bool) string {
	if failed {
		return "error"
	}
	return "ok"
}

// callAttrs assembles the record attributes in their documented order.
func callAttrs(req mcp.Request, contextName string, failed bool, took time.Duration) []slog.Attr {
	var attrs []slog.Attr
	if tag := sessionTag(requestSessionID(req)); tag != "" {
		attrs = append(attrs, slog.String("session", tag))
	}
	tool, raw := requestToolCall(req)
	attrs = append(attrs,
		slog.String("tool", sanitizeValue(tool)),
		slog.String("context", sanitizeValue(contextName)))
	attrs = append(attrs, operationAttrs(tool, raw)...)
	return append(attrs,
		slog.String("outcome", outcomeText(failed)),
		slog.Duration("duration", took))
}

// requestSessionID returns the session ID of req, or "" when there is none.
func requestSessionID(req mcp.Request) string {
	if ss, ok := req.GetSession().(*mcp.ServerSession); ok && ss != nil {
		return ss.ID()
	}
	return ""
}

// requestToolCall returns the tool name and raw arguments of a tools/call request.
func requestToolCall(req mcp.Request) (string, json.RawMessage) {
	if p, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok && p != nil {
		return p.Name, p.Arguments
	}
	return "", nil
}

// operationAttrs selects the loggable arguments of one tool call.
//
// The tool is the tool name as received and raw holds the raw JSON arguments
// (which may be empty or invalid).
//
// It returns attributes for the allow-listed arguments of tool that are
// present in raw and non-zero, in allow-list order, each value passed through
// sanitizeValue (selectors through redactSelector first). Unknown tools, empty
// or undecodable arguments yield no attributes; an argument of the wrong JSON
// type is skipped.
func operationAttrs(tool string, raw json.RawMessage) []slog.Attr {
	allowed := loggedArgs[tool]
	if len(allowed) == 0 || len(raw) == 0 {
		return nil
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil
	}
	var attrs []slog.Attr
	for _, a := range allowed {
		if attr, ok := argAttr(a, args[a.arg]); ok {
			attrs = append(attrs, attr)
		}
	}
	return attrs
}

// argAttr converts one decoded argument value into its attribute. It reports
// false for absent, zero-valued or wrongly typed values.
func argAttr(a loggedArg, v any) (slog.Attr, bool) {
	switch x := v.(type) {
	case string:
		if x == "" || (a.kind != argString && a.kind != argSelector) {
			break
		}
		if a.kind == argSelector {
			x = redactSelector(x)
		}
		return slog.String(a.attr, sanitizeValue(x)), true
	case bool:
		if x && a.kind == argBool {
			return slog.Bool(a.attr, x), true
		}
	case float64:
		if x != 0 && a.kind == argInt {
			return slog.Int64(a.attr, int64(x)), true
		}
	}
	return slog.Attr{}, false
}

// redactSelector masks secret-bearing values in a label or field selector.
//
// The selector is a Kubernetes selector, e.g. "app=web,env in (a,b),!canary".
// The result has the value of every requirement whose key looks secret-bearing
// replaced by "***" (a parenthesized set becomes "(***)"). Requirements are
// split on commas outside parentheses. A secret-bearing key with an
// unterminated or otherwise unparsable set fails closed: "password in (hunter2"
// becomes "password in (***)". Requirements without a value, or with
// non-secret keys, are returned unchanged.
func redactSelector(selector string) string {
	parts := splitRequirements(selector)
	for i, p := range parts {
		parts[i] = redactRequirement(p)
	}
	return strings.Join(parts, ",")
}

// splitRequirements splits s on commas that are outside parentheses.
func splitRequirements(s string) []string {
	var parts []string
	depth, start := 0, 0
	for i, r := range s {
		switch {
		case r == '(':
			depth++
		case r == ')' && depth > 0:
			depth--
		case r == ',' && depth == 0:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

// redactRequirement masks the value of one selector requirement when its key
// looks secret-bearing.
func redactRequirement(req string) string {
	if m := setRequirement.FindStringSubmatch(req); m != nil {
		if isSecretKey(strings.Fields(m[1])[0]) {
			return m[1] + redactedSet
		}
		return req
	}
	if m := openSetRequirement.FindStringSubmatch(req); m != nil && isSecretKey(strings.Fields(m[1])[0]) {
		return m[1] + redactedSet
	}
	if m := valueRequirement.FindStringSubmatch(req); m != nil && isSecretKey(m[1]) {
		return m[1] + m[2] + redactedValue
	}
	return req
}

// isSecretKey reports whether a selector key looks secret-bearing.
func isSecretKey(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	for _, part := range secretKeyParts {
		if strings.Contains(key, part) {
			return true
		}
	}
	return false
}

// sanitizeValue makes a string safe to log as a single attribute value.
//
// Returns: s with control characters replaced by '?', truncated to 256 bytes
// on a rune boundary with the suffix "...(truncated)" appended when cut.
func sanitizeValue(s string) string {
	s = strings.Map(maskControl, s)
	if len(s) <= maxLoggedValue {
		return s
	}
	cut := maxLoggedValue
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + truncationSuffix
}

// maskControl maps control characters to '?' and leaves other runes alone.
func maskControl(r rune) rune {
	if unicode.IsControl(r) {
		return '?'
	}
	return r
}

// sessionTag returns a short, non-reversible tag for an MCP session ID.
//
// Returns: "" for an empty id, otherwise the first 8 hex characters of the
// SHA-256 of id.
func sessionTag(id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])[:sessionTagHexSize]
}
