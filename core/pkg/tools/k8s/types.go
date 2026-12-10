package k8s

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Options configures a Kubernetes MCP server instance. The zero value is valid
// and means: default kubeconfig loading rules, kubeconfig current-context, no
// restrictions, text output, and the built-in limits (30s request timeout,
// 200 tail lines, 262144-byte caps). Negative values are invalid.
type Options struct {
	// Kubeconfig is an explicit kubeconfig path. Empty uses client-go default
	// loading rules (KUBECONFIG, then ~/.kube/config).
	Kubeconfig string
	// Context is the initial context. Empty uses the kubeconfig current-context.
	Context string
	// AllowedContexts limits which contexts may be active or switched to.
	// Empty means no restriction.
	AllowedContexts []string
	// AllowedNamespaces limits which namespaces may be read. Empty means no restriction.
	AllowedNamespaces []string
	// OutputFormat is the default output format: "text" or "json". Empty means "text".
	OutputFormat string
	// AIMode selects structured (JSON) errors. Successful output is compact
	// text by default in every mode; request JSON per call with format=json.
	AIMode bool
	// RequestTimeout bounds each API call. Zero means 30s.
	RequestTimeout time.Duration
	// DefaultTailLines applies when a logs call omits tail_lines. Zero means 200.
	DefaultTailLines int64
	// MaxLogBytes caps log output. Zero means 262144.
	MaxLogBytes int
	// MaxOutputBytes caps all non-log output. Zero means 262144.
	MaxOutputBytes int
	// OperationLogger receives one record per tools/call: tool, session tag,
	// context, allow-listed target arguments, outcome and duration. Nil disables
	// operation logging. Records never contain results, tokens, cluster endpoints
	// or user identities. The logger must be safe for concurrent use (every
	// *slog.Logger is) and may be shared by all sessions.
	OperationLogger *slog.Logger
}

// ContextInfo describes one kubeconfig context.
type ContextInfo struct {
	Name      string `json:"name"`
	Cluster   string `json:"cluster"`
	Server    string `json:"server"`
	User      string `json:"user"`
	Namespace string `json:"namespace"` // kubeconfig namespace, "default" when unset
	Active    bool   `json:"active"`
	Allowed   bool   `json:"allowed"`
}

// Cluster is the read-only view of one Kubernetes cluster at a time. It is the
// only way tool handlers reach the API server, and the seam used by unit tests.
// Implementations are safe for concurrent use.
type Cluster interface {
	// Current reports the active context.
	Current() ContextInfo

	// Contexts lists contexts from a fresh read of the kubeconfig, flagging the
	// active one and those excluded by AllowedContexts.
	// Errors: kubeconfig unreadable.
	Contexts() ([]ContextInfo, error)

	// UseContext switches the active context in memory and rebuilds clients and
	// the discovery cache. The kubeconfig is re-read first; the file is never written.
	// Errors: unknown context (message lists available); context not allowed
	// (message lists allowed); client construction failed. On error the
	// previously active context stays active.
	UseContext(ctx context.Context, name string) (ContextInfo, error)

	// APIResources lists discoverable resource kinds, optionally filtered by
	// API group and/or namespaced-ness. Secrets are included in the listing.
	// Errors: discovery failure; when discovery is partial, results gathered so
	// far are returned together with an error wrapping ErrPartialDiscovery.
	APIResources(ctx context.Context, f APIResourceFilter) ([]APIResource, error)

	// ResolveKind maps a user-supplied kind (singular, plural, short name, or
	// group-qualified such as "deployments.apps") to a unique resource.
	// Errors: no match (message suggests k8s_api_resources); ambiguous match
	// (candidates listed); ErrSecretsRefused when the match is core/v1 secrets.
	ResolveKind(ctx context.Context, kind string) (APIResource, error)

	// Table fetches one object or a list in server-side Table form.
	// Errors: scope violations (ErrScope); API errors (Forbidden, NotFound, ...)
	// as *APIError; timeout.
	Table(ctx context.Context, req GetRequest) (*Table, error)

	// Object fetches one object with managedFields and last-applied-configuration
	// stripped.
	// Errors: as Table.
	Object(ctx context.Context, req GetRequest) (*unstructured.Unstructured, error)

	// ObjectList fetches a list with each item cleaned like Object, honouring
	// selectors, Limit and Continue; the continue token is in the list metadata.
	// Namespaces items outside AllowedNamespaces are dropped.
	// Errors: as Table.
	ObjectList(ctx context.Context, req GetRequest) (*unstructured.UnstructuredList, error)

	// Events lists events matching the filter, sorted by last timestamp ascending.
	// Errors: scope violations; API errors.
	Events(ctx context.Context, f EventFilter) ([]corev1.Event, error)

	// Logs reads container logs, bounded by the request limits.
	// Errors: ambiguous or unknown container (names listed); API errors; timeout.
	Logs(ctx context.Context, req LogRequest) (LogResult, error)

	// Metrics reads pod or node usage from the metrics API.
	// Errors: ErrMetricsUnavailable on 404/503 (not retried); API errors.
	Metrics(ctx context.Context, req MetricsRequest) (*MetricsResult, error)
}

// APIResource is one discovered resource kind.
type APIResource struct {
	Group      string   `json:"group"`
	Version    string   `json:"version"`
	Name       string   `json:"name"` // plural, e.g. "deployments"
	Kind       string   `json:"kind"` // e.g. "Deployment"
	ShortNames []string `json:"shortNames"`
	Namespaced bool     `json:"namespaced"`
	Verbs      []string `json:"verbs"`
}

// Readable reports whether the resource supports get or list.
func (r APIResource) Readable() bool {
	return slices.Contains(r.Verbs, "get") || slices.Contains(r.Verbs, "list")
}

// APIResourceFilter narrows APIResources. Group "" matches all groups; the
// core group is selected with the literal "core". Namespaced nil matches both.
type APIResourceFilter struct {
	Group      string
	Namespaced *bool
}

// GetRequest identifies what Table and Object fetch.
type GetRequest struct {
	Resource      APIResource // already resolved via ResolveKind
	Name          string      // empty = list
	Namespace     string      // empty = the active context's default namespace
	AllNamespaces bool
	LabelSelector string
	FieldSelector string
	Limit         int64  // 0 = no limit
	Continue      string // continue token from a previous call
}

// Table is the server-side Table representation of a list or single object.
type Table struct {
	Columns       []TableColumn
	Rows          []TableRow
	Continue      string // non-empty when more results exist
	RemainingItem *int64 // nil when the server did not report it
}

// TableColumn names one printer column.
type TableColumn struct {
	Name     string
	Type     string
	Priority int32 // > 0 columns are hidden unless output=wide, like kubectl
}

// TableRow holds one object's cells plus the metadata needed to relate objects.
type TableRow struct {
	Cells     []any
	Namespace string
	Name      string
	UID       string
	Owners    []OwnerRef // from the row's PartialObjectMetadata
}

// OwnerRef is a trimmed metav1.OwnerReference.
type OwnerRef struct {
	Kind string
	Name string
	UID  string
}

// EventFilter selects events.
type EventFilter struct {
	Namespace     string // empty = active context default namespace
	AllNamespaces bool
	ObjectKind    string // with ObjectName, becomes an involvedObject field selector
	ObjectName    string
	WarningsOnly  bool
}

// LogRequest selects container logs. At most one of Since and SinceTime is set.
type LogRequest struct {
	Namespace string
	Pod       string
	Container string // empty = auto-select when the pod has exactly one
	Previous  bool
	TailLines int64 // already resolved against DefaultTailLines by the handler
	Since     *time.Duration
	SinceTime *time.Time
	// Timestamps prefixes every line with its RFC 3339 timestamp.
	Timestamps bool
}

// LogResult is the bounded log text for one container.
type LogResult struct {
	Container    string
	Text         string
	Truncated    bool
	OmittedBytes int // bytes dropped from the start (oldest) when Truncated
	// Restarts and LastTermination describe the container's restart history
	// (zero/empty when the pod reports none), so a reader of the current logs
	// learns that an earlier instance died.
	Restarts        int32  `json:",omitempty"`
	LastTermination string `json:",omitempty"`
}

// MetricsRequest selects pod or node usage.
type MetricsRequest struct {
	Target        string // "pods" or "nodes"
	Namespace     string
	AllNamespaces bool
	LabelSelector string
}

// MetricsResult carries exactly one of Pods or Nodes, matching the request Target.
type MetricsResult struct {
	Pods  []PodUsage
	Nodes []NodeUsage
}

// PodUsage is per-container usage for one pod.
type PodUsage struct {
	Namespace  string
	Name       string
	Containers []ContainerUsage
}

// ContainerUsage is CPU (millicores) and memory (bytes) for one container.
type ContainerUsage struct {
	Name        string
	CPUMilli    int64
	MemoryBytes int64
}

// NodeUsage is CPU (millicores) and memory (bytes) for one node.
type NodeUsage struct {
	Name        string
	CPUMilli    int64
	MemoryBytes int64
}

// APIError is a Kubernetes API failure surfaced to the model.
type APIError struct {
	Reason    string // metav1.StatusReason, e.g. "Forbidden", "NotFound"
	Message   string // message from the API server
	Verb      string
	Resource  string
	Namespace string
	Context   string // active context at failure time
	Server    string // API server URL, set for transport-level failures
}

// Error renders the failure on one line, including every populated attribute.
func (e *APIError) Error() string {
	var attrs []string
	for _, kv := range [][2]string{
		{"verb", e.Verb}, {"resource", e.Resource}, {"namespace", e.Namespace},
		{"context", e.Context}, {"server", e.Server},
	} {
		if kv[1] != "" {
			attrs = append(attrs, kv[0]+"="+kv[1])
		}
	}
	head := e.Reason
	if head == "" {
		head = "Error"
	}
	msg := fmt.Sprintf("%s: %s", head, e.Message)
	if len(attrs) > 0 {
		msg += " (" + strings.Join(attrs, " ") + ")"
	}
	return msg
}

// reasonInvalidArgument is the APIError reason of argument decoding and
// validation failures.
const reasonInvalidArgument = "InvalidArgument"

// invalidArgument wraps err as an *APIError with Reason "InvalidArgument" and
// the error text as Message. It returns nil for a nil err and returns err
// unchanged when it is already an *APIError.
func invalidArgument(err error) error {
	if err == nil {
		return nil
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return err
	}
	return &APIError{Reason: reasonInvalidArgument, Message: err.Error()}
}

// Sentinel errors, matched with errors.Is.
var (
	ErrSecretsRefused     = errors.New("secrets are never read by this server")
	ErrScope              = errors.New("request violates the allowed namespaces")
	ErrMetricsUnavailable = errors.New("metrics-server not available")
	ErrPartialDiscovery   = errors.New("API discovery returned partial results")
)
