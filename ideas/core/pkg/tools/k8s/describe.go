package k8s

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// childNode is one owned object, with the objects it owns in turn.
type childNode struct {
	Kind     string      `json:"kind"`
	Name     string      `json:"name"`
	Children []childNode `json:"children,omitempty"`
}

// describeData is the JSON payload of k8s_describe.
type describeData struct {
	Object   map[string]any `json:"object"`
	Events   []eventEntry   `json:"events"`
	Children []childNode    `json:"children,omitempty"`
	// Allocation is set for Nodes in summary output when their pods were read.
	Allocation *allocation `json:"allocation,omitempty"`
}

// describeArgs are the k8s_describe tool arguments.
type describeArgs struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Output    string `json:"output"`
	Format    string `json:"format"`
	// NodePods caps the pods listed for a Node: 0 = defaultNodePods,
	// noNodePodsLimit = all. Other kinds ignore it.
	NodePods int `json:"node_pods"`
}

// resolveObjectRequest resolves kind and returns the request for the named
// object together with its effective namespace.
func (ks *k8sServer) resolveObjectRequest(ctx context.Context, cur ContextInfo, kind, name, namespace string) (GetRequest, string, error) {
	res, err := ks.cluster.ResolveKind(ctx, kind)
	if err != nil {
		return GetRequest{}, "", err
	}
	greq := GetRequest{Resource: res, Name: name, Namespace: namespace}
	ns, err := resolveNamespace(greq, cur.Namespace)
	if err != nil {
		return GetRequest{}, "", err
	}
	return greq, ns, nil
}

// filterOwned returns the items that have an owner reference with the given UID.
func filterOwned(items []unstructured.Unstructured, uid string) []unstructured.Unstructured {
	var out []unstructured.Unstructured
	for i := range items {
		for _, ref := range items[i].GetOwnerReferences() {
			if string(ref.UID) == uid {
				out = append(out, items[i])
				break
			}
		}
	}
	return out
}

// toChildNodes converts items into childNodes of the given kind.
func toChildNodes(kind string, items []unstructured.Unstructured) []childNode {
	nodes := make([]childNode, len(items))
	for i := range items {
		nodes[i] = childNode{Kind: kind, Name: items[i].GetName()}
	}
	return nodes
}

// listItems lists every object of the resolved kind in ns.
func (ks *k8sServer) listItems(ctx context.Context, kind, ns string) ([]unstructured.Unstructured, error) {
	res, err := ks.cluster.ResolveKind(ctx, kind)
	if err != nil {
		return nil, err
	}
	list, err := ks.cluster.ObjectList(ctx, GetRequest{Resource: res, Namespace: ns})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// collapseEmptyReplicaSets removes ReplicaSets that own no pods from nodes and
// returns the remaining nodes with the number removed.
func collapseEmptyReplicaSets(nodes []childNode) ([]childNode, int) {
	kept := make([]childNode, 0, len(nodes))
	for _, n := range nodes {
		if n.Kind == "ReplicaSet" && len(n.Children) == 0 {
			continue
		}
		kept = append(kept, n)
	}
	return kept, len(nodes) - len(kept)
}

// describeChildren returns the objects owned by obj, one level down for
// Deployments (ReplicaSets and their Pods) and StatefulSets/DaemonSets (Pods).
// Other kinds have no children.
func (ks *k8sServer) describeChildren(ctx context.Context, obj *unstructured.Unstructured, ns string) ([]childNode, error) {
	uid := string(obj.GetUID())
	switch obj.GetKind() {
	case "StatefulSet", "DaemonSet":
		pods, err := ks.listItems(ctx, "pods", ns)
		if err != nil {
			return nil, err
		}
		return toChildNodes("Pod", filterOwned(pods, uid)), nil
	case "Deployment":
		sets, err := ks.listItems(ctx, "replicasets.apps", ns)
		if err != nil {
			return nil, err
		}
		pods, err := ks.listItems(ctx, "pods", ns)
		if err != nil {
			return nil, err
		}
		owned := filterOwned(sets, uid)
		nodes := toChildNodes("ReplicaSet", owned)
		for i := range owned {
			nodes[i].Children = toChildNodes("Pod", filterOwned(pods, string(owned[i].GetUID())))
		}
		return nodes, nil
	}
	return nil, nil
}

// nodeSections reads the non-terminated pods on the node and returns the
// allocation with the Allocated and Pods sections. When the pods cannot be
// read it returns a nil allocation and a single note line instead.
func (ks *k8sServer) nodeSections(ctx context.Context, node *corev1.Node, limit int) (*allocation, []string) {
	pods, err := listTyped[corev1.Pod](ctx, ks.cluster, "pods", GetRequest{
		AllNamespaces: true, FieldSelector: fmt.Sprintf(nodePodsFieldSelector, node.Name),
	})
	if err != nil {
		return nil, []string{nodePodsNote(err)}
	}
	if limit == 0 {
		limit = defaultNodePods
	}
	a := nodeAllocation(node, pods)
	return &a, append(renderAllocation(a), renderNodePods(node.Name, pods, limit)...)
}

// describeTool describes k8s_describe.
func describeTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        ToolDescribe,
		Description: "Describes one object: a curated summary (Pods and Nodes) or cleaned YAML (other kinds), its events oldest to newest, and the objects it owns one level down. For Nodes it also lists the pods on the node (node_pods sets how many). Use output=full for the complete object. Secrets are never read.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"kind":      map[string]any{"type": "string", "description": "Resource kind, e.g. pods, deployments.apps"},
				"name":      map[string]any{"type": "string", "description": "Object name"},
				"namespace": map[string]any{"type": "string", "description": "Namespace; defaults to the context namespace"},
				"output":    map[string]any{"type": "string", "enum": []string{outputSummary, outputFull}, "description": "summary (default) or full (complete object as YAML)"},
				"format":    formatProperty(),
				"node_pods": map[string]any{"type": "integer", "minimum": noNodePodsLimit, "description": "Kind Node only: pods listed under Pods on node; default 15 (largest memory request first), -1 lists all, N lists at most N. Ignored for other kinds"},
			},
			"required": []string{"kind", "name"},
		},
	}
}

func (ks *k8sServer) handleDescribe(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cur := ks.cluster.Current()
	var args describeArgs
	if err := decodeArgs(req.Params.Arguments, &args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	if err := validateDescribeArgs(args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	format, err := ks.fmt.resolveFormat(args.Format)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	greq, ns, err := ks.resolveObjectRequest(ctx, cur, args.Kind, args.Name, args.Namespace)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	obj, err := ks.cluster.Object(ctx, greq)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	events, err := ks.cluster.Events(ctx, EventFilter{Namespace: ns, ObjectKind: obj.GetKind(), ObjectName: args.Name})
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	children, err := ks.describeChildren(ctx, obj, ns)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	object, body := obj.Object, ""
	if args.Output == outputFull {
		body = toYAML(obj.Object)
	} else {
		object, body = cleanForSummary(obj.Object), summarizeObject(obj.Object)
	}
	data := describeData{Object: object, Events: toEventEntries(events), Children: children}
	if args.Output != outputFull && obj.GetKind() == "Node" && obj.GetAPIVersion() == "v1" {
		var node corev1.Node
		if runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &node) == nil {
			var lines []string
			data.Allocation, lines = ks.nodeSections(ctx, &node, args.NodePods)
			body += "\n" + strings.Join(lines, "\n")
		}
	}
	return ks.respond(format, cur, ns, renderDescribe(body, events, children), data), nil
}
