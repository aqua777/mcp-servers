package k8s

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// containerNames lists the regular, init and ephemeral container names of pod.
func containerNames(pod *corev1.Pod) []string {
	var names []string
	for _, c := range pod.Spec.InitContainers {
		names = append(names, c.Name)
	}
	for _, c := range pod.Spec.Containers {
		names = append(names, c.Name)
	}
	for _, c := range pod.Spec.EphemeralContainers {
		names = append(names, c.Name)
	}
	return names
}

// selectContainer returns the container to read: the requested one when it
// exists, or the only container when none was requested.
// Errors: ambiguous or unknown container; the message lists every valid name.
func selectContainer(pod *corev1.Pod, requested string) (string, error) {
	names := containerNames(pod)
	list := strings.Join(names, ", ")
	switch {
	case requested == "" && len(names) == 1:
		return names[0], nil
	case requested == "":
		return "", fmt.Errorf("pod %q has several containers; specify one of: %s", pod.Name, list)
	}
	for _, n := range names {
		if n == requested {
			return n, nil
		}
	}
	return "", fmt.Errorf("container %q not found in pod %q; valid containers: %s", requested, pod.Name, list)
}

// truncateLogTail keeps the newest bytes of text up to limit, aligned to a line
// boundary, and returns how many bytes were dropped from the start. When the
// newest limit bytes hold no line break, they are kept as they are.
func truncateLogTail(text string, limit int) (kept string, omittedBytes int) {
	if len(text) <= limit {
		return text, 0
	}
	cut := len(text) - limit
	if text[cut-1] != '\n' {
		if nl := strings.IndexByte(text[cut:], '\n'); nl >= 0 && cut+nl+1 < len(text) {
			cut += nl + 1
		}
	}
	return text[cut:], cut
}

// logOptions builds the pod log query for req.
func logOptions(container string, req LogRequest) *corev1.PodLogOptions {
	opts := &corev1.PodLogOptions{Container: container, Previous: req.Previous}
	if req.TailLines > 0 {
		opts.TailLines = &req.TailLines
	}
	if req.Since != nil {
		seconds := int64(req.Since.Seconds())
		opts.SinceSeconds = &seconds
	}
	if req.SinceTime != nil {
		t := metav1.NewTime(*req.SinceTime)
		opts.SinceTime = &t
	}
	return opts
}

// Logs reads container logs, keeping the newest MaxLogBytes bytes.
func (c *kubeCluster) Logs(ctx context.Context, req LogRequest) (LogResult, error) {
	ns, err := c.authorizeScope(GetRequest{Resource: APIResource{Namespaced: true}, Namespace: req.Namespace})
	if err != nil {
		return LogResult{}, err
	}
	cs := c.current()
	pod, err := cs.typed.CoreV1().Pods(ns).Get(ctx, req.Pod, metav1.GetOptions{})
	if err != nil {
		return LogResult{}, toAPIError(cs.info, err, "get", "pods", ns)
	}
	container, err := selectContainer(pod, req.Container)
	if err != nil {
		return LogResult{}, err
	}
	stream, err := cs.typed.CoreV1().Pods(ns).GetLogs(req.Pod, logOptions(container, req)).Stream(ctx)
	if err != nil {
		return LogResult{}, toAPIError(cs.info, err, "get", "pods/log", ns)
	}
	defer stream.Close()
	body, err := io.ReadAll(stream)
	if err != nil {
		return LogResult{}, toAPIError(cs.info, err, "get", "pods/log", ns)
	}
	text, omitted := truncateLogTail(string(body), c.opts.MaxLogBytes)
	return LogResult{Container: container, Text: text, Truncated: omitted > 0, OmittedBytes: omitted}, nil
}

// logsArgs are the k8s_get_logs tool arguments.
type logsArgs struct {
	Pod       string `json:"pod"`
	Namespace string `json:"namespace"`
	Container string `json:"container"`
	Previous  bool   `json:"previous"`
	TailLines int64  `json:"tail_lines"`
	Since     string `json:"since"`
	Format    string `json:"format"`
}

// request builds the LogRequest, resolving TailLines 0 to defaultTail.
func (a logsArgs) request(defaultTail int64) (LogRequest, error) {
	req := LogRequest{Namespace: a.Namespace, Pod: a.Pod, Container: a.Container, Previous: a.Previous, TailLines: a.TailLines}
	if req.TailLines == 0 {
		req.TailLines = defaultTail
	}
	if a.Since != "" {
		var err error
		if req.Since, req.SinceTime, err = parseSince(a.Since); err != nil {
			return LogRequest{}, err
		}
	}
	return req, nil
}

// logsTool describes k8s_get_logs.
func logsTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        ToolGetLogs,
		Description: "Reads the newest log lines of a pod container (never follows). Use previous=true for the last crashed instance.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pod":        map[string]any{"type": "string", "description": "Pod name"},
				"namespace":  map[string]any{"type": "string", "description": "Namespace; defaults to the context namespace"},
				"container":  map[string]any{"type": "string", "description": "Container name; required when the pod has several (init and ephemeral included)"},
				"previous":   map[string]any{"type": "boolean", "description": "Logs of the previous container instance"},
				"tail_lines": map[string]any{"type": "integer", "minimum": 0, "description": "Number of newest lines; 0 or omitted uses the server default"},
				"since":      map[string]any{"type": "string", "description": "Only logs newer than a duration (90s, 5m) or an RFC 3339 timestamp"},
				"format":     formatProperty(),
			},
			"required": []string{"pod"},
		},
	}
}

func (ks *k8sServer) handleGetLogs(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cur := ks.cluster.Current()
	var args logsArgs
	if err := decodeArgs(req.Params.Arguments, &args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	if err := validateLogsArgs(args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	format, err := ks.fmt.resolveFormat(args.Format)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	lreq, err := args.request(ks.defaultTailLines)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	result, err := ks.cluster.Logs(ctx, lreq)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	ns := args.Namespace
	if ns == "" {
		ns = cur.Namespace
	}
	res, err := ks.fmt.okLimit(format, cur, ns, renderLogs(result), result, noLimit)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	return res, nil
}
