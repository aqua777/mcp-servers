package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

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
	opts := &corev1.PodLogOptions{Container: container, Previous: req.Previous, Timestamps: req.Timestamps}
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
		return LogResult{}, toObjectError(cs.info, err, "get", "pods", ns, req.Pod)
	}
	container, err := selectContainer(pod, req.Container)
	if err != nil {
		return LogResult{}, err
	}
	stream, err := cs.typed.CoreV1().Pods(ns).GetLogs(req.Pod, logOptions(container, req)).Stream(ctx)
	if err != nil {
		return LogResult{}, previousLogError(toAPIError(cs.info, err, "get", "pods/log", ns), container, req)
	}
	defer stream.Close()
	body, err := io.ReadAll(stream)
	if err != nil {
		return LogResult{}, toAPIError(cs.info, err, "get", "pods/log", ns)
	}
	text, omitted := truncateLogTail(string(body), c.opts.MaxLogBytes)
	res := LogResult{Container: container, Text: text, Truncated: omitted > 0, OmittedBytes: omitted}
	res.Restarts, res.LastTermination = restartHistory(pod, container)
	return res, nil
}

// previousLogError turns the API's terse "previous terminated container ... not
// found" into a message that says what it means. Other errors pass through.
func previousLogError(err error, container string, req LogRequest) error {
	var apiErr *APIError
	if !req.Previous || !errors.As(err, &apiErr) || !strings.Contains(apiErr.Message, "previous terminated container") {
		return err
	}
	fixed := *apiErr
	fixed.Message = fmt.Sprintf("no previous instance of container %q in pod %q: it has not restarted (previous terminated container not found); read the current logs without previous=true", container, req.Pod)
	return &fixed
}

// restartHistory reports a container's restart count and last termination.
func restartHistory(pod *corev1.Pod, container string) (restarts int32, last string) {
	for _, group := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses, pod.Status.EphemeralContainerStatuses} {
		for _, cs := range group {
			if cs.Name != container {
				continue
			}
			if t := cs.LastTerminationState.Terminated; t != nil {
				last = fmt.Sprintf("%s exit=%d at %s", t.Reason, t.ExitCode, ts(t.FinishedAt.Time))
			}
			return cs.RestartCount, last
		}
	}
	return 0, ""
}
