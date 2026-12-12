package k8s

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/openapi"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Cluster is the single seam between tool handlers and a Kubernetes cluster.
// It exists so tests can substitute client-go fakes
// (discovery/fake, dynamic/fake, kubernetes/fake) plus two small hand-written
// fakes (TableClient, openapi.Client) that client-go does not provide.
// Implementations must be safe for concurrent use.
type Cluster interface {
	// Discovery returns the discovery client (api groups, resources, preferred versions).
	Discovery() discovery.DiscoveryInterface
	// Dynamic returns the dynamic client (single-object GET, metrics.k8s.io reads).
	Dynamic() dynamic.Interface
	// CoreV1 returns the typed core client; used for pod logs, pod lookup and events.
	CoreV1() corev1client.CoreV1Interface
	// OpenAPIV3 returns the discovery OpenAPI v3 client (explain).
	OpenAPIV3() openapi.Client
	// Tables returns the server-side Table client (get lists).
	Tables() TableClient
}

// TableClient fetches the API server Table representation of a resource
// (Accept: application/json;as=Table;g=meta.k8s.io;v=v1, includeObject=Metadata).
type TableClient interface {
	// List returns the Table for a collection.
	//
	// Args:
	//   gvr: resolved resource
	//   namespace: namespace to list; empty means cluster-wide (all namespaces
	//     for namespaced resources, or the collection of a cluster-scoped resource)
	//   opts: label/field selectors and limit; zero values mean "not set"
	//
	// Returns:
	//   the Table, including Continue in ListMeta when more rows exist
	//
	// Raises:
	//   ErrTableUnsupported: response Kind is not "Table"
	//   error: any API error (Forbidden, NotFound, timeout), wrapped
	List(ctx context.Context, gvr schema.GroupVersionResource, namespace string, opts metav1.ListOptions) (*metav1.Table, error)
}

// restCluster is the Cluster backed by real client-go clients.
type restCluster struct {
	discovery discovery.DiscoveryInterface
	dynamic   dynamic.Interface
	core      corev1client.CoreV1Interface
	tables    TableClient
}

func (c *restCluster) Discovery() discovery.DiscoveryInterface { return c.discovery }
func (c *restCluster) Dynamic() dynamic.Interface              { return c.dynamic }
func (c *restCluster) CoreV1() corev1client.CoreV1Interface    { return c.core }
func (c *restCluster) OpenAPIV3() openapi.Client               { return c.discovery.OpenAPIV3() }

// Tables returns the REST-backed Table client.
func (c *restCluster) Tables() TableClient { return c.tables }

// NewCluster builds a Cluster from Options using clientcmd.
//
// With Options.Kubeconfig empty it uses clientcmd.NewDefaultClientConfigLoadingRules();
// otherwise ExplicitPath is set to Options.Kubeconfig. Options.Context, when
// non-empty, is applied as CurrentContext override. The kubeconfig namespace
// is intentionally never consulted. The constructor validates the
// configuration only; it does not contact the cluster.
//
// Raises:
//
//	ErrKubeconfig: explicit file missing/unreadable, no kubeconfig found in
//	  the lookup chain, kubeconfig has no usable cluster/user, or client
//	  construction failed
//	ErrContextNotFound: Options.Context non-empty and absent from kubeconfig
func NewCluster(opts Options) (Cluster, error) {
	cfg, err := loadRESTConfig(opts)
	if err != nil {
		return nil, err
	}
	return newRESTCluster(cfg)
}

// loadRESTConfig resolves Options into a REST config without contacting the
// cluster. It never falls back to in-cluster configuration.
func loadRESTConfig(opts Options) (*rest.Config, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if opts.Kubeconfig != "" {
		rules = &clientcmd.ClientConfigLoadingRules{ExplicitPath: opts.Kubeconfig}
	}
	raw, err := rules.Load()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKubeconfig, err)
	}
	if opts.Context != "" {
		if _, ok := raw.Contexts[opts.Context]; !ok {
			return nil, fmt.Errorf("%w: context %q not found in kubeconfig", ErrContextNotFound, opts.Context)
		}
	} else if raw.CurrentContext == "" {
		return nil, fmt.Errorf("%w: no current-context set and no context requested", ErrKubeconfig)
	}
	overrides := &clientcmd.ConfigOverrides{CurrentContext: opts.Context}
	cfg, err := clientcmd.NewNonInteractiveClientConfig(*raw, "", overrides, rules).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKubeconfig, err)
	}
	return cfg, nil
}

// newRESTCluster constructs the real clients from a REST config.
func newRESTCluster(cfg *rest.Config) (*restCluster, error) {
	disc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: building discovery client: %w", ErrKubeconfig, err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: building dynamic client: %w", ErrKubeconfig, err)
	}
	core, err := corev1client.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: building core client: %w", ErrKubeconfig, err)
	}
	tables, err := newTableClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKubeconfig, err)
	}
	return &restCluster{discovery: disc, dynamic: dyn, core: core, tables: tables}, nil
}
