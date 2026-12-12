package k8s

import (
	"context"
	"fmt"
	"strings"

	"github.com/aqua777/mcp-servers/common"
	"github.com/aqua777/mcp-servers/core/pkg/runtime"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tool name constants.
const (
	ToolGet         = "get"
	ToolDescribe    = "describe"
	ToolLogs        = "logs"
	ToolExplain     = "explain"
	ToolTop         = "top"
	ToolAPIResource = "api_resources"
	ToolAPIVersions = "api_versions"
)

const (
	serverName    = "mcp-k8s"
	serverVersion = "1.1.0"
)

// warningPrefix marks non-fatal condition blocks in a tool result.
const warningPrefix = "# warning: "

// init registers NewServer with runtime.Register(common.MCP_K8s, NewServer).
// The registration keeps k8s-mcp discoverable like every other server;
// cmd/k8s-mcp does not call runtime.Run because runtime serves stdio only,
// which this server does not support.
func init() {
	runtime.Register(common.MCP_K8s, NewServer)
}

// server holds the Cluster; its methods are the tool handlers.
type server struct{ cluster Cluster }

// NewServer is the runtime.ServerFactory for k8s-mcp.
//
// Args:
//
//	ctx: unused for construction; honored by no background work
//	opts: must be a k8s.Options value
//
// Raises:
//
//	error: opts is nil or not a k8s.Options (message includes %T)
//	error: any error from NewCluster (ErrKubeconfig, ErrContextNotFound)
func NewServer(_ context.Context, opts any) (*mcp.Server, error) {
	o, ok := opts.(Options)
	if !ok {
		return nil, fmt.Errorf("k8s: expected k8s.Options, got %T", opts)
	}
	cluster, err := NewCluster(o)
	if err != nil {
		return nil, err
	}
	return NewServerWithCluster(cluster)
}

// NewServerWithCluster builds an *mcp.Server over an existing Cluster. It is
// what cmd/k8s-mcp calls for each MCP session, and what tests call with fakes.
//
// Raises:
//
//	error: cluster is nil
func NewServerWithCluster(cluster Cluster) (*mcp.Server, error) {
	return NewServerWithLog(cluster, nil)
}

// NewServerWithLog is NewServerWithCluster plus an operation log: when oplog
// is not nil, every tool call of the returned server is logged to it. A nil
// oplog disables operation logging.
//
// Raises:
//
//	error: cluster is nil
func NewServerWithLog(cluster Cluster, oplog *OperationLog) (*mcp.Server, error) {
	if cluster == nil {
		return nil, fmt.Errorf("k8s: cluster must not be nil")
	}
	s := &server{cluster: cluster}
	srv := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: serverVersion}, nil)
	if oplog != nil {
		srv.AddReceivingMiddleware(oplog.Middleware())
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        ToolGet,
		Description: "Get Kubernetes objects (kubectl get): a list as TSV (at most 1000 rows, with a truncation warning; at standard, repeated events are collapsed into counts), or one object by name as YAML with Secret values redacted. Lists of namespaced resources need namespace or allNamespaces; selectors and limit apply to lists only.",
	}, s.handleGet)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        ToolDescribe,
		Description: "Describe one Kubernetes object (kubectl describe) as structured YAML. standard is a summary, in this order: a summary header from the server's printer columns, the object trimmed (no annotations, pod volumes listed by name and type, deep spec content shown as placeholders such as <7 items>), owner references, pod containers (one short entry per container merging spec and status, resources in Mi/Gi or cores), and events with repeats collapsed into counts. full returns the complete object with every container and event. minimal returns identity and owner references. Secret values are always redacted.",
	}, s.handleDescribe)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        ToolExplain,
		Description: "Explain a resource schema or a dotted field path (kubectl explain) from the cluster OpenAPI v3 document (Kubernetes 1.27 or later) as YAML: minimal lists field types, standard adds descriptions and required fields, full expands nested fields to depth 10.",
	}, s.handleExplain)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        ToolAPIResource,
		Description: "List the API resources served by the cluster (kubectl api-resources) as TSV, with optional apiGroup, namespaced and verbs filters. Columns: minimal NAME; standard NAME, SHORTNAMES, APIVERSION, NAMESPACED, KIND; full adds VERBS and CATEGORIES. The verbs filter works at every verbosity. Subresources are excluded and the core group is listed only when apiGroup is omitted. When some groups fail discovery the rest are returned with a \"# warning: discovery failed for some groups\" block, so a missing resource can mean a failed group.",
	}, s.handleAPIResources)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        ToolAPIVersions,
		Description: "List the API group/versions served by the cluster (kubectl api-versions) as TSV",
	}, s.handleAPIVersions)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        ToolLogs,
		Description: "Read pod logs (kubectl logs) as text, at most 1 MiB, from one container (container is required when the pod has several; init containers count), with optional tailLines, sinceSeconds, previous and timestamps. standard and full add a metadata block; an empty result carries a warning block explaining why. Logs are not redacted.",
	}, s.handleLogs)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        ToolTop,
		Description: "Show node or pod CPU and memory usage (kubectl top) from metrics.k8s.io as TSV. Memory is shown in Mi/Gi at standard; nodes include CPU% and MEMORY% of allocatable. Lists are ordered by sortBy: cpu (default, highest first), memory (highest first) or name. Pod lists return at most 100 pods and node lists at most 1000, with a truncation warning; limit asks for fewer. name addresses one node or one pod (pods also need namespace).",
	}, s.handleTop)
	return srv, nil
}

// textResult builds a tool result whose Content[0] is the primary payload,
// followed by one "# warning: " block per warning.
func textResult(text string, warnings ...string) *mcp.CallToolResult {
	content := make([]mcp.Content, 0, 1+len(warnings))
	content = append(content, &mcp.TextContent{Text: text})
	for _, w := range warnings {
		content = append(content, &mcp.TextContent{Text: warningPrefix + strings.TrimSpace(w)})
	}
	return &mcp.CallToolResult{Content: content}
}
