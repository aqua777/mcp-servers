package k8s

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Rollout verdicts.
const (
	verdictComplete   = "complete"
	verdictInProgress = "in progress"
	verdictStalled    = "stalled"

	reasonDeadlineExceeded = "ProgressDeadlineExceeded"
	reasonPaused           = "Paused"
)

// rolloutKinds are the workload kinds rolloutVerdict understands.
var rolloutKinds = []string{"Deployment", "StatefulSet", "DaemonSet"}

// RolloutStatus is the result of rolloutVerdict.
type RolloutStatus struct {
	Kind       string
	Name       string
	Desired    int64
	Updated    int64
	Ready      int64
	Available  int64
	Conditions []RolloutCondition
	Verdict    string
	Reason     string
}

// RolloutCondition is a trimmed workload condition.
type RolloutCondition struct {
	Type    string
	Status  string
	Reason  string
	Message string
}

// errUnsupportedRolloutKind names the supported kinds.
func errUnsupportedRolloutKind(kind string) error {
	return fmt.Errorf("rollout status supports Deployment, StatefulSet and DaemonSet, not %q", kind)
}

// isRolloutKind reports whether kind is one of rolloutKinds.
func isRolloutKind(kind string) bool {
	for _, k := range rolloutKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// intField reads an integer from obj at path, returning def when absent.
func intField(obj *unstructured.Unstructured, def int64, path ...string) int64 {
	if v, found, err := unstructured.NestedInt64(obj.Object, path...); err == nil && found {
		return v
	}
	return def
}

// rolloutCounts reads the replica counts that describe obj's rollout. Ready
// and Available fall back to each other where a kind reports only one.
func rolloutCounts(obj *unstructured.Unstructured) (desired, updated, ready, available int64) {
	if obj.GetKind() == "DaemonSet" {
		return intField(obj, 0, "status", "desiredNumberScheduled"), intField(obj, 0, "status", "updatedNumberScheduled"),
			intField(obj, 0, "status", "numberReady"), intField(obj, 0, "status", "numberAvailable")
	}
	ready = intField(obj, 0, "status", "readyReplicas")
	available = intField(obj, ready, "status", "availableReplicas")
	return intField(obj, 1, "spec", "replicas"), intField(obj, 0, "status", "updatedReplicas"), ready, available
}

// rolloutConditions reads status.conditions.
func rolloutConditions(obj *unstructured.Unstructured) []RolloutCondition {
	items, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	var out []RolloutCondition
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		str := func(key string) string { s, _ := m[key].(string); return s }
		out = append(out, RolloutCondition{Type: str("type"), Status: str("status"), Reason: str("reason"), Message: str("message")})
	}
	return out
}

// deadlineExceeded reports whether a condition carries ProgressDeadlineExceeded.
func deadlineExceeded(conds []RolloutCondition) bool {
	for _, c := range conds {
		if c.Reason == reasonDeadlineExceeded && c.Status == "False" {
			return true
		}
	}
	return false
}

// rolloutPending reports whether obj has changes that are not yet rolled out.
func rolloutPending(obj *unstructured.Unstructured, st RolloutStatus) bool {
	if intField(obj, 0, "metadata", "generation") > intField(obj, 0, "status", "observedGeneration") {
		return true
	}
	if st.Updated < st.Desired || st.Available < st.Desired {
		return true
	}
	switch st.Kind {
	case "Deployment":
		return intField(obj, 0, "status", "replicas") > st.Updated || st.Available < st.Updated
	case "StatefulSet":
		current, _, _ := unstructured.NestedString(obj.Object, "status", "currentRevision")
		update, _, _ := unstructured.NestedString(obj.Object, "status", "updateRevision")
		return update != "" && current != update
	}
	return false
}

// rolloutVerdict derives the rollout state of a Deployment, StatefulSet or
// DaemonSet from its object.
//
// Returns: RolloutStatus with Desired/Updated/Ready/Available counts, the
//
//	conditions, Verdict ("complete" | "in progress" | "stalled") and Reason
//	(e.g. "ProgressDeadlineExceeded"; empty when none).
//
// Errors: kind outside the three supported kinds (message names them).
func rolloutVerdict(obj *unstructured.Unstructured) (RolloutStatus, error) {
	if !isRolloutKind(obj.GetKind()) {
		return RolloutStatus{}, errUnsupportedRolloutKind(obj.GetKind())
	}
	st := RolloutStatus{Kind: obj.GetKind(), Name: obj.GetName(), Conditions: rolloutConditions(obj)}
	st.Desired, st.Updated, st.Ready, st.Available = rolloutCounts(obj)
	paused, _, _ := unstructured.NestedBool(obj.Object, "spec", "paused")
	switch {
	case deadlineExceeded(st.Conditions):
		st.Verdict, st.Reason = verdictStalled, reasonDeadlineExceeded
	case paused:
		st.Verdict, st.Reason = verdictStalled, reasonPaused
	case rolloutPending(obj, st):
		st.Verdict = verdictInProgress
	default:
		st.Verdict = verdictComplete
	}
	return st, nil
}

// rolloutArgs are the k8s_rollout_status tool arguments.
type rolloutArgs struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Format    string `json:"format"`
}

// rolloutTool describes k8s_rollout_status.
func rolloutTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        ToolRolloutStatus,
		Description: "Reports whether a Deployment, StatefulSet or DaemonSet rollout is complete, in progress or stalled, with replica counts and conditions",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"kind":      map[string]any{"type": "string", "description": "deployment, statefulset or daemonset (or resource.group form)"},
				"name":      map[string]any{"type": "string", "description": "Workload name"},
				"namespace": map[string]any{"type": "string", "description": "Namespace; defaults to the context namespace"},
				"format":    formatProperty(),
			},
			"required": []string{"kind", "name"},
		},
	}
}

func (ks *k8sServer) handleRolloutStatus(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cur := ks.cluster.Current()
	var args rolloutArgs
	if err := decodeArgs(req.Params.Arguments, &args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	if err := validateObjectArgs(args.Kind, args.Name, args.Namespace); err != nil {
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
	if !isRolloutKind(greq.Resource.Kind) {
		return ks.fmt.fail(cur, errUnsupportedRolloutKind(greq.Resource.Kind)), nil
	}
	obj, err := ks.cluster.Object(ctx, greq)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	status, err := rolloutVerdict(obj)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	return ks.respond(format, cur, ns, renderRollout(status), status), nil
}
