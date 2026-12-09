package k8s

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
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
//
// Methods for resource reads, events, logs and metrics are added by the phases
// that implement them.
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
