package k8s

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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
	// AIMode forces JSON output by default and structured errors.
	AIMode bool
	// RequestTimeout bounds each API call. Zero means 30s.
	RequestTimeout time.Duration
	// DefaultTailLines applies when a logs call omits tail_lines. Zero means 200.
	DefaultTailLines int64
	// MaxLogBytes caps log output. Zero means 262144.
	MaxLogBytes int
	// MaxOutputBytes caps all non-log output. Zero means 262144.
	MaxOutputBytes int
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
	Name string
	Type string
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

// Sentinel errors, matched with errors.Is.
var (
	ErrSecretsRefused     = errors.New("secrets are never read by this server")
	ErrScope              = errors.New("request violates the allowed namespaces")
	ErrMetricsUnavailable = errors.New("metrics-server not available")
	ErrPartialDiscovery   = errors.New("API discovery returned partial results")
)
