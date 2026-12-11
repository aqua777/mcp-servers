package k8s

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

const defaultNamespace = "default"

// clientSet holds every client built for one context. All share a rest.Config
// wrapped with readOnlyTransport.
type clientSet struct {
	info      ContextInfo
	restCfg   *rest.Config // retained for tests that assert the produced rest.Config
	typed     kubernetes.Interface
	dynamic   dynamic.Interface
	discovery discovery.DiscoveryInterface
	kinds     *discoveryCache
}

// kubeCluster is the kubeconfig-backed Cluster implementation.
type kubeCluster struct {
	opts Options

	mu     sync.RWMutex
	active *clientSet
}

// newLoadingRules returns the standard client-go loading rules, with
// ExplicitPath set when kubeconfig is non-empty. Rules are created per call so
// the environment and files are read afresh.
func newLoadingRules(kubeconfig string) *clientcmd.ClientConfigLoadingRules {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	return rules
}

// loadRawConfig reads and merges the kubeconfig without resolving credentials.
func loadRawConfig(rules *clientcmd.ClientConfigLoadingRules) (*clientcmdapi.Config, error) {
	raw, err := rules.Load()
	if err != nil {
		return nil, fmt.Errorf("loading kubeconfig: %w", err)
	}
	return raw, nil
}

// isContextAllowed reports whether name passes the allowlist (empty = all).
func isContextAllowed(allowed []string, name string) bool {
	return len(allowed) == 0 || slices.Contains(allowed, name)
}

// sortedContextNames returns the kubeconfig context names in alphabetical order.
func sortedContextNames(raw *clientcmdapi.Config) []string {
	names := make([]string, 0, len(raw.Contexts))
	for name := range raw.Contexts {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// buildContextInfo describes the named context; the caller guarantees it exists.
func buildContextInfo(raw *clientcmdapi.Config, name string, allowed []string) ContextInfo {
	kc := raw.Contexts[name]
	ci := ContextInfo{
		Name:      name,
		Cluster:   kc.Cluster,
		User:      kc.AuthInfo,
		Namespace: kc.Namespace,
		Allowed:   isContextAllowed(allowed, name),
	}
	if ci.Namespace == "" {
		ci.Namespace = defaultNamespace
	}
	if cl, ok := raw.Clusters[kc.Cluster]; ok && cl != nil {
		ci.Server = cl.Server
	}
	return ci
}

// buildRestConfig produces the rest.Config for a context through clientcmd.
// Its only modifications are the read-only Wrap and the request Timeout.
func buildRestConfig(rules *clientcmd.ClientConfigLoadingRules, contextName string, opts Options) (*rest.Config, error) {
	overrides := &clientcmd.ConfigOverrides{CurrentContext: contextName}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("building client config for context %q: %w", contextName, err)
	}
	cfg.Wrap(readOnlyTransport)
	cfg.Timeout = opts.RequestTimeout
	return cfg, nil
}

// buildClientSet constructs the typed, dynamic and discovery clients from cfg.
func buildClientSet(cfg *rest.Config, info ContextInfo) (*clientSet, error) {
	typed, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating typed client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating dynamic client: %w", err)
	}
	disc := typed.Discovery()
	return &clientSet{info: info, restCfg: cfg, typed: typed, dynamic: dyn, discovery: disc, kinds: newDiscoveryCache(disc)}, nil
}

// checkContextSelectable returns an error when name is unknown or not allowed.
func checkContextSelectable(raw *clientcmdapi.Config, name string, allowed []string) error {
	if _, ok := raw.Contexts[name]; !ok {
		return fmt.Errorf("unknown context %q; available contexts: %s", name, strings.Join(sortedContextNames(raw), ", "))
	}
	if !isContextAllowed(allowed, name) {
		return fmt.Errorf("context %q is not allowed; allowed contexts: %s", name, strings.Join(allowed, ", "))
	}
	return nil
}

// activate re-reads the kubeconfig and builds the clients for the named context.
func (c *kubeCluster) activate(name string) (*clientSet, error) {
	rules := newLoadingRules(c.opts.Kubeconfig)
	raw, err := loadRawConfig(rules)
	if err != nil {
		return nil, err
	}
	if len(raw.Contexts) == 0 {
		return nil, fmt.Errorf("kubeconfig defines no contexts")
	}
	if name == "" {
		name = raw.CurrentContext
	}
	if name == "" {
		return nil, fmt.Errorf("kubeconfig has no current-context; available contexts: %s", strings.Join(sortedContextNames(raw), ", "))
	}
	if err := checkContextSelectable(raw, name, c.opts.AllowedContexts); err != nil {
		return nil, err
	}
	cfg, err := buildRestConfig(rules, name, c.opts)
	if err != nil {
		return nil, err
	}
	info := buildContextInfo(raw, name, c.opts.AllowedContexts)
	info.Active = true
	return buildClientSet(cfg, info)
}

// newCluster loads the kubeconfig, activates the initial context and returns a
// Cluster whose every client is wrapped with readOnlyTransport.
//
// Args:    opts: options already passed through normalizeOptions.
// Returns: a ready Cluster.
// Errors:  kubeconfig unreadable or without contexts; initial context unknown
//
//	or not allowed.
func newCluster(opts Options) (Cluster, error) {
	c := &kubeCluster{opts: opts}
	cs, err := c.activate(opts.Context)
	if err != nil {
		return nil, err
	}
	c.active = cs
	return c, nil
}

// current returns the active client set.
func (c *kubeCluster) current() *clientSet {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.active
}

// Current reports the active context.
func (c *kubeCluster) Current() ContextInfo {
	return c.current().info
}

// Contexts lists contexts from a fresh read of the kubeconfig.
func (c *kubeCluster) Contexts() ([]ContextInfo, error) {
	raw, err := loadRawConfig(newLoadingRules(c.opts.Kubeconfig))
	if err != nil {
		return nil, err
	}
	activeName := c.Current().Name
	names := sortedContextNames(raw)
	out := make([]ContextInfo, 0, len(names))
	for _, name := range names {
		ci := buildContextInfo(raw, name, c.opts.AllowedContexts)
		ci.Active = name == activeName
		out = append(out, ci)
	}
	return out, nil
}

// UseContext switches the active context in memory.
func (c *kubeCluster) UseContext(ctx context.Context, name string) (ContextInfo, error) {
	if err := ctx.Err(); err != nil {
		return ContextInfo{}, err
	}
	cs, err := c.activate(name)
	if err != nil {
		return ContextInfo{}, err
	}
	c.mu.Lock()
	c.active = cs
	c.mu.Unlock()
	return cs.info, nil
}
