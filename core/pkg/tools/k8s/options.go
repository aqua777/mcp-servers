package k8s

// Options configures cluster access. It is the opts value expected by the
// factory registered under common.MCP_K8s.
type Options struct {
	// Kubeconfig is an explicit kubeconfig file path. Empty means "not set":
	// clientcmd default loading rules apply ($KUBECONFIG list, then
	// ~/.kube/config).
	Kubeconfig string
	// Context is the kube context name. Empty means "not set": the
	// kubeconfig current-context is used.
	Context string
}
