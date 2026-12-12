package k8s

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// logTruncationWarning is the warning appended when output is cut at MaxLogBytes.
var logTruncationWarning = fmt.Sprintf("output truncated at %d bytes; use tailLines or sinceSeconds", MaxLogBytes)

// LogsInput is the input of the logs tool.
type LogsInput struct {
	Verbosity string `json:"verbosity" jsonschema:"Output detail: minimal, standard or full"`
	Namespace string `json:"namespace" jsonschema:"Pod namespace"`
	Pod       string `json:"pod" jsonschema:"Pod name"`
	// Container is required when the pod has more than one container
	// (init containers count); empty means "not set" and is valid only for
	// single-container pods.
	Container string `json:"container,omitempty" jsonschema:"Container name; required for multi-container pods"`
	Previous  bool   `json:"previous,omitempty" jsonschema:"Logs of the previous container instance"`
	// TailLines: 0 means not set (no tail restriction). Must be >= 0.
	TailLines int64 `json:"tailLines,omitempty" jsonschema:"Only the last N lines (N >= 0; omit for all)"`
	// SinceSeconds: 0 means not set. Must be >= 0.
	SinceSeconds int64 `json:"sinceSeconds,omitempty" jsonschema:"Only logs newer than N seconds (N >= 0; omit for all)"`
	Timestamps   bool  `json:"timestamps,omitempty" jsonschema:"Prefix each line with its RFC3339 timestamp"`
}

// handleLogs returns pod logs as plain text in Content[0]. At most MaxLogBytes
// are returned, cut back to the last complete line (a single line longer than
// the limit is hard-cut), followed by a truncation warning block. Verbosity:
//
//	minimal:  log text only (plus the truncation warning when applicable)
//	standard: + YAML block {namespace, pod, container, bytes, truncated}
//	full:     standard + {previous, tailLines, sinceSeconds, timestamps}
//
// A read that returns zero bytes adds the warning block built by
// emptyLogNote at every verbosity, after the metadata block. Logs are
// application output and are not redacted.
//
// Raises:
//
//	ErrInvalidVerbosity: bad verbosity
//	ErrInvalidArgument: Namespace or Pod empty; TailLines or SinceSeconds < 0;
//	  Container empty on a multi-container pod or not in the pod (the message
//	  lists the container names)
//	error: pod GET / log stream failed, wrapped
func (s *server) handleLogs(ctx context.Context, _ *mcp.CallToolRequest, in LogsInput) (*mcp.CallToolResult, any, error) {
	v, err := ParseVerbosity(in.Verbosity)
	if err != nil {
		return nil, nil, err
	}
	if err := validateLogsInput(in); err != nil {
		return nil, nil, err
	}
	pods := s.cluster.CoreV1().Pods(in.Namespace)
	pod, err := pods.Get(ctx, in.Pod, metav1.GetOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("getting pod %q: %w", in.Pod, err)
	}
	container, err := selectContainer(pod, in.Container)
	if err != nil {
		return nil, nil, err
	}
	data, err := readLogs(ctx, pods.GetLogs(in.Pod, podLogOptions(in, container)))
	if err != nil {
		return nil, nil, fmt.Errorf("reading logs of pod %q: %w", in.Pod, err)
	}
	text, truncated := truncateLog(data, MaxLogBytes)

	var warnings []string
	if truncated {
		warnings = append(warnings, logTruncationWarning)
	}
	if len(text) == 0 {
		warnings = append(warnings, emptyLogNote(in, container))
	}
	res := textResult(string(text), warnings...)
	if v == VerbosityMinimal {
		return res, nil, nil
	}
	meta, err := FormatValue(logMetadata(in, container, len(text), truncated, v))
	if err != nil {
		return nil, nil, err
	}
	res.Content = slices.Insert(res.Content, 1, mcp.Content(&mcp.TextContent{Text: meta}))
	return res, nil, nil
}

// emptyLogNote builds the text of the warning block for a log read that
// returned zero bytes (without the "# warning: " prefix, which textResult
// adds). tailLines is not mentioned: it cannot make a non-empty log empty.
func emptyLogNote(in LogsInput, container string) string {
	note := fmt.Sprintf("no log output: container %q of pod %q wrote nothing to stdout or stderr", container, in.Pod)
	if in.SinceSeconds > 0 {
		note += fmt.Sprintf(" in the last %d seconds", in.SinceSeconds)
	}
	if in.Previous {
		note += " in its previous instance"
	}
	note += "; it may log to a file or another destination, or may not have logged yet"
	if in.SinceSeconds > 0 {
		note += "; try a larger sinceSeconds or omit it"
	}
	if !in.Previous {
		note += "; for a restarted container try previous=true"
	}
	return note
}

// validateLogsInput rejects empty identifiers and negative counters.
func validateLogsInput(in LogsInput) error {
	switch {
	case in.Namespace == "":
		return fmt.Errorf("%w: namespace is required", ErrInvalidArgument)
	case in.Pod == "":
		return fmt.Errorf("%w: pod is required", ErrInvalidArgument)
	case in.TailLines < 0:
		return fmt.Errorf("%w: tailLines %d must be >= 0", ErrInvalidArgument, in.TailLines)
	case in.SinceSeconds < 0:
		return fmt.Errorf("%w: sinceSeconds %d must be >= 0", ErrInvalidArgument, in.SinceSeconds)
	}
	return nil
}

// podContainerNames lists the container names of a pod, containers first and
// init containers after them.
func podContainerNames(pod *corev1.Pod) []string {
	names := make([]string, 0, len(pod.Spec.Containers)+len(pod.Spec.InitContainers))
	for _, c := range pod.Spec.Containers {
		names = append(names, c.Name)
	}
	for _, c := range pod.Spec.InitContainers {
		names = append(names, c.Name)
	}
	return names
}

// selectContainer resolves the container to read: the requested one when it
// exists, or the only container when none is requested.
func selectContainer(pod *corev1.Pod, requested string) (string, error) {
	names := podContainerNames(pod)
	if requested == "" {
		if len(names) == 1 {
			return names[0], nil
		}
		return "", fmt.Errorf("%w: pod has containers %v; set container", ErrInvalidArgument, names)
	}
	if !slices.Contains(names, requested) {
		return "", fmt.Errorf("%w: container %q not found; pod has containers %v", ErrInvalidArgument, requested, names)
	}
	return requested, nil
}

// podLogOptions maps the tool input to PodLogOptions; unset counters stay nil.
// LimitBytes is one above MaxLogBytes so truncation is detectable.
func podLogOptions(in LogsInput, container string) *corev1.PodLogOptions {
	limit := int64(MaxLogBytes + 1)
	opts := &corev1.PodLogOptions{
		Container:  container,
		Previous:   in.Previous,
		Timestamps: in.Timestamps,
		LimitBytes: &limit,
	}
	if in.TailLines > 0 {
		opts.TailLines = &in.TailLines
	}
	if in.SinceSeconds > 0 {
		opts.SinceSeconds = &in.SinceSeconds
	}
	return opts
}

// logStreamer opens a log stream (satisfied by *rest.Request).
type logStreamer interface {
	Stream(ctx context.Context) (io.ReadCloser, error)
}

// readLogs reads at most MaxLogBytes+1 bytes from the stream.
func readLogs(ctx context.Context, req logStreamer) ([]byte, error) {
	stream, err := req.Stream(ctx)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	return io.ReadAll(io.LimitReader(stream, MaxLogBytes+1))
}

// truncateLog returns data cut to at most limit bytes, ending at the last
// complete line when it contains one (otherwise at a UTF-8 boundary), and whether anything was cut.
func truncateLog(data []byte, limit int) ([]byte, bool) {
	if len(data) <= limit {
		return data, false
	}
	cut := data[:limit]
	if data[limit] == '\n' {
		return cut, true
	}
	if i := bytes.LastIndexByte(cut, '\n'); i >= 0 {
		return cut[:i+1], true
	}
	return cut[:runeBoundary(data, limit)], true
}

// runeBoundary returns the largest index n <= limit at which data can be cut
// without splitting a UTF-8 sequence; data must be longer than limit.
func runeBoundary(data []byte, limit int) int {
	n := limit
	for n > 0 && !utf8.RuneStart(data[n]) {
		n--
	}
	return n
}

// logMetadata builds the YAML block that follows the log text.
func logMetadata(in LogsInput, container string, size int, truncated bool, v Verbosity) map[string]any {
	meta := map[string]any{
		"namespace": in.Namespace,
		"pod":       in.Pod,
		"container": container,
		"bytes":     size,
		"truncated": truncated,
	}
	if v == VerbosityFull {
		meta["previous"] = in.Previous
		meta["tailLines"] = in.TailLines
		meta["sinceSeconds"] = in.SinceSeconds
		meta["timestamps"] = in.Timestamps
	}
	return meta
}
