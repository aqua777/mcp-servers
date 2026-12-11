package k8s

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// metricsAPIPath is the metrics.k8s.io group version path served by metrics-server.
const metricsAPIPath = "/apis/metrics.k8s.io/v1beta1"

// metricsList is the subset of PodMetricsList and NodeMetricsList that is read.
type metricsList struct {
	Items []metricsItem `json:"items"`
}

// metricsItem is one PodMetrics or NodeMetrics object.
type metricsItem struct {
	Metadata   metav1.ObjectMeta  `json:"metadata"`
	Usage      metricsQuantities  `json:"usage"`
	Containers []metricsContainer `json:"containers"`
}

// metricsContainer is the usage of one container in a PodMetrics object.
type metricsContainer struct {
	Name  string            `json:"name"`
	Usage metricsQuantities `json:"usage"`
}

// metricsQuantities holds CPU and memory quantities.
type metricsQuantities struct {
	CPU    resource.Quantity `json:"cpu"`
	Memory resource.Quantity `json:"memory"`
}

// metricsPath builds the metrics API path for the target within namespace.
func metricsPath(target, namespace string) string {
	if target == targetPods && namespace != "" {
		return metricsAPIPath + "/namespaces/" + url.PathEscape(namespace) + "/pods"
	}
	return metricsAPIPath + "/" + target
}

// toMetricsResult converts a decoded metrics list for the given target.
func toMetricsResult(target string, list metricsList) *MetricsResult {
	out := &MetricsResult{}
	for _, item := range list.Items {
		if target == targetNodes {
			out.Nodes = append(out.Nodes, NodeUsage{
				Name: item.Metadata.Name, CPUMilli: item.Usage.CPU.MilliValue(), MemoryBytes: item.Usage.Memory.Value(),
			})
			continue
		}
		pod := PodUsage{Namespace: item.Metadata.Namespace, Name: item.Metadata.Name}
		for _, c := range item.Containers {
			pod.Containers = append(pod.Containers, ContainerUsage{
				Name: c.Name, CPUMilli: c.Usage.CPU.MilliValue(), MemoryBytes: c.Usage.Memory.Value(),
			})
		}
		out.Pods = append(out.Pods, pod)
	}
	return out
}

// Metrics reads pod or node usage from the metrics API with a single GET.
func (c *kubeCluster) Metrics(ctx context.Context, req MetricsRequest) (*MetricsResult, error) {
	if req.Target != targetPods && req.Target != targetNodes {
		return nil, fmt.Errorf("invalid target %q: must be %q or %q", req.Target, targetPods, targetNodes)
	}
	namespaced := req.Target == targetPods
	ns, err := c.authorizeScope(GetRequest{
		Resource: APIResource{Namespaced: namespaced}, Namespace: req.Namespace, AllNamespaces: req.AllNamespaces,
	})
	if err != nil {
		return nil, err
	}
	cs := c.current()
	r := cs.typed.CoreV1().RESTClient().Get().AbsPath(metricsPath(req.Target, ns))
	if req.LabelSelector != "" {
		r = r.Param("labelSelector", req.LabelSelector)
	}
	raw, err := r.Do(ctx).Raw()
	if apierrors.IsNotFound(err) || apierrors.IsServiceUnavailable(err) {
		return nil, fmt.Errorf("%w: the metrics.k8s.io API did not answer; install or check metrics-server (%v)", ErrMetricsUnavailable, err)
	}
	if err != nil {
		return nil, toAPIError(cs.info, err, "list", req.Target+".metrics.k8s.io", ns)
	}
	var list metricsList
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("decoding metrics response: %w", err)
	}
	return toMetricsResult(req.Target, list), nil
}

// topArgs are the k8s_top tool arguments.
type topArgs struct {
	Target        string `json:"target"`
	Namespace     string `json:"namespace"`
	AllNamespaces bool   `json:"all_namespaces"`
	LabelSelector string `json:"label_selector"`
	Format        string `json:"format"`
	SortBy        string `json:"sort_by"`
	Limit         int    `json:"limit"`
	Containers    bool   `json:"containers"`
}

// topData is the JSON payload of k8s_top: the rows shown and the row count before limiting.
type topData struct {
	Total int        `json:"total"`
	Rows  []usageRow `json:"rows"`
	Note  string     `json:"note,omitempty"`
}

// topTool describes k8s_top.
func topTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        ToolTop,
		Description: "Shows current CPU and memory usage of pods or nodes from metrics-server as a tab-separated table. Pods are one row each (percent of requests and of memory limit); nodes show percent of allocatable. Sorted by cpu descending and limited to 25 rows by default. Percentages cost one extra pods or nodes list; if it fails, usage is still returned with '-' percentages and a note",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target":         map[string]any{"type": "string", "enum": []string{targetPods, targetNodes}, "description": "What to measure"},
				"namespace":      map[string]any{"type": "string", "description": "Namespace for pods; defaults to the context namespace"},
				"all_namespaces": map[string]any{"type": "boolean", "description": "Pods across all namespaces"},
				"label_selector": map[string]any{"type": "string", "description": "Label selector, e.g. app=web"},
				"format":         formatProperty(),
				"sort_by":        map[string]any{"type": "string", "enum": []string{sortByCPU, sortByMemory, sortByPressure, sortByName}, "description": "Row order: cpu or memory descending, pressure (higher of CPU% and MEM% of allocatable, descending; nodes only), name ascending; default cpu"},
				"limit":          map[string]any{"type": "integer", "minimum": noTopLimit, "description": "Rows returned; default 25, -1 returns all; a footer states how many were cut"},
				"containers":     map[string]any{"type": "boolean", "description": "Pods only: one row per container (pod/container) instead of one row per pod"},
			},
			"required": []string{"target"},
		},
	}
}

func (ks *k8sServer) handleTop(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cur := ks.cluster.Current()
	var args topArgs
	if err := decodeArgs(req.Params.Arguments, &args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	if err := validateTopArgs(args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	format, err := ks.fmt.resolveFormat(args.Format)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	result, err := ks.cluster.Metrics(ctx, MetricsRequest{
		Target: args.Target, Namespace: args.Namespace, AllNamespaces: args.AllNamespaces, LabelSelector: args.LabelSelector,
	})
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	ns := ""
	if args.Target == targetPods && !args.AllNamespaces {
		ns = args.Namespace
		if ns == "" {
			ns = cur.Namespace
		}
	}
	rows, note := ks.topRows(ctx, args, result)
	sortBy := cmp.Or(args.SortBy, sortByCPU)
	sortUsageRows(rows, sortBy)
	shown := limitRows(rows, args.Limit)
	text := renderUsageRows(shown, args.Target, args.AllNamespaces, len(rows), sortBy)
	if note != "" {
		text += "\n" + note
	}
	return ks.respond(format, cur, ns, text, topData{Total: len(rows), Rows: shown, Note: note}), nil
}

// topRows builds the usage rows with the pods or nodes read for percentages.
// When that read fails the rows keep their usage and the note says why.
func (ks *k8sServer) topRows(ctx context.Context, args topArgs, result *MetricsResult) ([]usageRow, string) {
	if args.Target == targetNodes {
		nodes, err := listTyped[corev1.Node](ctx, ks.cluster, "nodes", GetRequest{})
		if err != nil {
			return nodeUsageRows(result.Nodes, nil), usageNote("nodes", err)
		}
		return nodeUsageRows(result.Nodes, nodeSpecs(nodes)), ""
	}
	pods, err := listTyped[corev1.Pod](ctx, ks.cluster, "pods", GetRequest{
		Namespace: args.Namespace, AllNamespaces: args.AllNamespaces, LabelSelector: args.LabelSelector,
	})
	if err != nil {
		return podUsageRows(result.Pods, nil, args.Containers), usageNote("pods", err)
	}
	return podUsageRows(result.Pods, podSpecs(pods), args.Containers), ""
}
