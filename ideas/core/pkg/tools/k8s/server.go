package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aqua777/mcp-servers/common"
	"github.com/aqua777/mcp-servers/core/pkg/runtime"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tool names.
const (
	ToolListContexts  = "k8s_list_contexts"
	ToolUseContext    = "k8s_use_context"
	ToolAPIResources  = "k8s_api_resources"
	ToolGetResources  = "k8s_get_resources"
	ToolDescribe      = "k8s_describe"
	ToolGetLogs       = "k8s_get_logs"
	ToolGetEvents     = "k8s_get_events"
	ToolTop           = "k8s_top"
	ToolRolloutStatus = "k8s_rollout_status"
	ToolServiceCheck  = "k8s_service_check"
)

func init() {
	runtime.Register(common.MCP_K8s, NewServer)
}

// k8sServer binds the tool handlers to a Cluster and a formatter.
type k8sServer struct {
	cluster          Cluster
	fmt              *formatter
	defaultTailLines int64
	maxLogBytes      int
}

// parseOptions converts the factory's opts argument into normalized Options.
func parseOptions(opts any) (Options, error) {
	var o Options
	switch v := opts.(type) {
	case nil:
	case Options:
		o = v
	default:
		return Options{}, fmt.Errorf("k8s server: invalid options type %T", opts)
	}
	return normalizeOptions(o)
}

// NewServer builds the Kubernetes MCP server and registers all tools. It is
// registered with the runtime under common.MCP_K8s from init().
//
// Args:
//
//	ctx:  accepted for the factory signature; unused. In-flight API calls are
//	      cancelled through each request's own context (see state.yaml).
//	opts: nil or an Options value. Any other type is rejected.
//
// Returns: the configured *mcp.Server, holding its own cluster state.
// Errors:  invalid options type; invalid options; kubeconfig cannot be loaded;
//
//	initial context missing, not allowed, or unusable.
func NewServer(ctx context.Context, opts any) (*mcp.Server, error) {
	options, err := parseOptions(opts)
	if err != nil {
		return nil, err
	}
	cluster, err := newCluster(options)
	if err != nil {
		return nil, fmt.Errorf("k8s server: %w", err)
	}
	return newServerWith(cluster, newFormatter(options), options), nil
}

// newServerWith registers the tools on a new MCP server over the given cluster.
// opts must have passed through normalizeOptions.
func newServerWith(cluster Cluster, f *formatter, opts Options) *mcp.Server {
	ks := &k8sServer{cluster: cluster, fmt: f, defaultTailLines: opts.DefaultTailLines, maxLogBytes: opts.MaxLogBytes}
	server := mcp.NewServer(&mcp.Implementation{Name: "mcp-k8s", Version: "1.0.0"}, &mcp.ServerOptions{})
	if opts.OperationLogger != nil {
		server.AddReceivingMiddleware(operationLog(opts.OperationLogger, cluster))
	}
	notDestructive := false

	server.AddTool(&mcp.Tool{
		Name:        ToolListContexts,
		Description: "Lists kubeconfig contexts with the active one marked, plus cluster, server, namespace and whether each context is allowed",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, ks.handleListContexts)

	server.AddTool(&mcp.Tool{
		Name:        ToolUseContext,
		Description: "Switches the active kubeconfig context in memory (the kubeconfig file is never modified). This is the only stateful tool.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: &notDestructive},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{"type": "string", "description": "Name of the kubeconfig context to activate"},
			},
			"required": []string{"name"},
		},
	}, ks.handleUseContext)

	server.AddTool(&mcp.Tool{
		Name:        ToolAPIResources,
		Description: "Discovers the resource kinds the cluster serves: plural name, short names, API version and scope, grouped one line per API version and scope. Use it to find the value for the kind argument of other tools. By default kinds that support neither get nor list are hidden and groups with more than 8 kinds on a line are collapsed to a count; pass api_group=<group> or name_contains=<text> to list every matching kind.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"api_group":     map[string]any{"type": "string", "description": "Only kinds in this API group; use \"core\" for the core group"},
				"namespaced":    map[string]any{"type": "boolean", "description": "true for namespaced kinds only, false for cluster-scoped only"},
				"name_contains": map[string]any{"type": "string", "description": "Only kinds whose plural name, kind or short name contains this text (case-insensitive)"},
				"format":        formatProperty(),
			},
		},
	}, ks.handleAPIResources)

	server.AddTool(&mcp.Tool{
		Name:        ToolGetResources,
		Description: "Lists or gets Kubernetes resources of a kind (singular, plural, short name or resource.group) as the server-side table kubectl get prints. Secrets are never read.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"kind":           map[string]any{"type": "string", "description": "Resource kind, e.g. pods, po, deployments.apps"},
				"name":           map[string]any{"type": "string", "description": "Object name; omit to list"},
				"namespace":      map[string]any{"type": "string", "description": "Namespace; defaults to the context namespace"},
				"all_namespaces": map[string]any{"type": "boolean", "description": "List across all namespaces"},
				"label_selector": map[string]any{"type": "string", "description": "Label selector, e.g. app=web"},
				"field_selector": map[string]any{"type": "string", "description": "Field selector, e.g. status.phase=Running"},
				"limit":          map[string]any{"type": "integer", "minimum": -1, "description": "Maximum number of items; 0 means no limit; must not be negative, except -1 is allowed only with problems_only (rows shown, default 50, -1 all)"},
				"continue":       map[string]any{"type": "string", "description": "Continue token from a previous limited call"},
				"output":         map[string]any{"type": "string", "enum": []string{outputSummary, outputWide, outputFull}, "description": "summary (default: the columns kubectl get prints), wide (adds node, IP, image and similar columns) or full (cleaned objects as YAML; works for a single object or a list)"},
				"format":         map[string]any{"type": "string", "enum": []string{formatText, formatJSON}, "description": "Response format"},
				"problems_only":  map[string]any{"type": "boolean", "description": "Pods only: list only pods that are not ready, failed, or restarted within the last hour, with the reason; limit caps rows shown (default 50, -1 all); not combinable with name, continue or output=full"},
			},
			"required": []string{"kind"},
		},
	}, ks.handleGetResources)

	server.AddTool(describeTool(), ks.handleDescribe)
	server.AddTool(logsTool(), ks.handleGetLogs)
	server.AddTool(eventsTool(), ks.handleGetEvents)
	server.AddTool(topTool(), ks.handleTop)
	server.AddTool(rolloutTool(), ks.handleRolloutStatus)
	server.AddTool(serviceCheckTool(), ks.handleServiceCheck)

	return server
}

// formatProperty is the schema of the per-call `format` argument.
func formatProperty() map[string]any {
	return map[string]any{"type": "string", "enum": []string{formatText, formatJSON}, "description": "Response format"}
}

// respond wraps a successful result, converting an encoding failure into a tool error.
func (ks *k8sServer) respond(format string, cur ContextInfo, namespace, text string, data any) *mcp.CallToolResult {
	res, err := ks.fmt.ok(format, cur, namespace, text, data)
	if err != nil {
		return ks.fmt.fail(cur, err)
	}
	return res
}

// decodeArgs unmarshals tool arguments into dst; absent arguments leave dst unchanged.
func decodeArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return invalidArgument(fmt.Errorf("invalid arguments: %w", err))
	}
	return nil
}

// requireArg returns an error naming field when value is empty.
func requireArg(field, value string) error {
	if value == "" {
		return fmt.Errorf("argument %q is required", field)
	}
	return nil
}

// renderContexts formats contexts as one line each, marking the active one.
func renderContexts(infos []ContextInfo) string {
	lines := make([]string, 0, len(infos))
	for _, ci := range infos {
		marker := " "
		if ci.Active {
			marker = "*"
		}
		lines = append(lines, fmt.Sprintf("%s %s  cluster=%s  server=%s  user=%s  namespace=%s  allowed=%t",
			marker, ci.Name, ci.Cluster, ci.Server, ci.User, ci.Namespace, ci.Allowed))
	}
	return strings.Join(lines, "\n")
}

// renderContext formats one context as a confirmation line.
func renderContext(ci ContextInfo) string {
	return fmt.Sprintf("active context: %s  server=%s  user=%s  namespace=%s", ci.Name, ci.Server, ci.User, ci.Namespace)
}

func (ks *k8sServer) handleListContexts(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cur := ks.cluster.Current()
	infos, err := ks.cluster.Contexts()
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	res, err := ks.fmt.ok(ks.fmt.format, cur, "", renderContexts(infos), infos)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	return res, nil
}

func (ks *k8sServer) handleUseContext(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cur := ks.cluster.Current()
	var args struct {
		Name string `json:"name"`
	}
	if err := decodeArgs(req.Params.Arguments, &args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	if err := requireArg("name", args.Name); err != nil {
		return ks.fmt.fail(cur, invalidArgument(err)), nil
	}
	ci, err := ks.cluster.UseContext(ctx, args.Name)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	res, err := ks.fmt.ok(ks.fmt.format, ci, "", renderContext(ci), ci)
	if err != nil {
		return ks.fmt.fail(ci, err), nil
	}
	return res, nil
}
