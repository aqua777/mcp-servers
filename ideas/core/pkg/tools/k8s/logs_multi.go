package k8s

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	// defaultLogPods and maxLogPods bound how many pods a workload or selector
	// request reads.
	defaultLogPods = 5
	maxLogPods     = 20
	// multiSectionTail is the default tail_lines per section when more than one
	// container is read.
	multiSectionTail = 50
	// grepScanLines is how many of the newest lines grep searches.
	grepScanLines = 5000
	// minSectionBytes is the smallest byte budget of one section.
	minSectionBytes = 4096
	// defaultMaxLineBytes is the longest log line returned when max_line_bytes is 0 and one container is read.
	defaultMaxLineBytes = 400
	// multiContainerLineBytes is the longest log line returned when several
	// containers are read and max_line_bytes is 0.
	multiContainerLineBytes = 240

	// noLineLimit is the max_line_bytes value that disables line truncation.
	noLineLimit = -1
)

// logsArgs are the k8s_get_logs tool arguments.
type logsArgs struct {
	Pod           string `json:"pod"`
	Workload      string `json:"workload"`
	LabelSelector string `json:"label_selector"`
	MaxPods       int    `json:"max_pods"`
	Namespace     string `json:"namespace"`
	Container     string `json:"container"`
	AllContainers bool   `json:"all_containers"`
	Previous      bool   `json:"previous"`
	TailLines     int64  `json:"tail_lines"`
	Since         string `json:"since"`
	Timestamps    bool   `json:"timestamps"`
	Grep          string `json:"grep"`
	MaxLineBytes  int    `json:"max_line_bytes"`
	IgnoreCase    bool   `json:"ignore_case"`
	Invert        bool   `json:"invert"`
	Format        string `json:"format"`
}

// request builds the base LogRequest (pod and container are set per target).
// TailLines is taken as given; the handler resolves defaults.
func (a logsArgs) request() (LogRequest, error) {
	req := LogRequest{Namespace: a.Namespace, Pod: a.Pod, Container: a.Container, Previous: a.Previous, TailLines: a.TailLines}
	if a.Since != "" {
		var err error
		if req.Since, req.SinceTime, err = parseSince(a.Since); err != nil {
			return LogRequest{}, invalidArgument(err)
		}
	}
	return req, nil
}

// compileGrep compiles the grep expression (RE2); ignoreCase prefixes (?i).
func compileGrep(expr string, ignoreCase bool) (*regexp.Regexp, error) {
	if ignoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid grep expression: %w", err)
	}
	return re, nil
}

// logFilter keeps the lines of text that match re (or do not, when invert),
// then the newest keep of them.
//
// Returns the kept text and how many lines matched and were scanned.
func logFilter(text string, re *regexp.Regexp, invert bool, keep int64) (kept string, matched, scanned int) {
	lines := strings.SplitAfter(text, "\n")
	var out []string
	for _, l := range lines {
		if l == "" {
			continue
		}
		scanned++
		if re.MatchString(strings.TrimRight(l, "\r\n")) != invert {
			out = append(out, l)
		}
	}
	matched = len(out)
	if keep > 0 && int64(len(out)) > keep {
		out = out[int64(len(out))-keep:]
	}
	return strings.Join(out, ""), matched, scanned
}

// lineLimit returns the line limit for a logs call: maxLineBytes when it is
// positive or noLineLimit, multiContainerLineBytes when it is 0 and several
// containers are read, defaultMaxLineBytes when it is 0 and one container is read.
func lineLimit(maxLineBytes int, containers int) int {
	switch {
	case maxLineBytes != 0:
		return maxLineBytes
	case containers > 1:
		return multiContainerLineBytes
	}
	return defaultMaxLineBytes
}

// truncateLines shortens every line of text longer than limit bytes to limit
// bytes (cut on a UTF-8 boundary) and appends "…[+N B]" where N is the number
// of bytes removed. Lines within the limit are unchanged, and noLineLimit returns
// text as is. limit must be positive or noLineLimit.
func truncateLines(text string, limit int) string {
	if limit == noLineLimit {
		return text
	}
	var b strings.Builder
	for _, l := range strings.SplitAfter(text, "\n") {
		body := strings.TrimRight(l, "\r\n")
		if len(body) <= limit {
			b.WriteString(l)
			continue
		}
		cut := limit
		for cut > 0 && !utf8.RuneStart(body[cut]) {
			cut--
		}
		fmt.Fprintf(&b, "%s…[+%d B]%s", body[:cut], len(body)-cut, l[len(body):])
	}
	return b.String()
}

// logTarget is one pod container to read; an empty Container lets the cluster
// pick the only container.
type logTarget struct {
	Pod       string
	Container string
}

// logSection is the result for one target.
type logSection struct {
	Pod             string `json:"pod"`
	Container       string `json:"container"`
	Text            string `json:"text,omitempty"`
	Truncated       bool   `json:"truncated,omitempty"`
	OmittedBytes    int    `json:"omittedBytes,omitempty"`
	Restarts        int32  `json:"restarts,omitempty"`
	LastTermination string `json:"lastTermination,omitempty"`
	Matched         int    `json:"matched,omitempty"`
	Scanned         int    `json:"scanned,omitempty"`
	Error           string `json:"error,omitempty"`
}

// logsData is the JSON payload of a multi-section k8s_get_logs call.
type logsData struct {
	Sections []logSection `json:"sections"`
	Notes    []string     `json:"notes,omitempty"`
}

// unhealthyFirst orders pods so the likeliest culprits are read first: pods
// that are not ready, then those with restarts, then by name.
func unhealthyFirst(pods []corev1.Pod) {
	rank := func(p *corev1.Pod) (notReady bool, restarts int32) {
		notReady = p.Status.Phase != corev1.PodRunning
		for _, cs := range p.Status.ContainerStatuses {
			notReady = notReady || !cs.Ready
			restarts += cs.RestartCount
		}
		return notReady, restarts
	}
	sort.SliceStable(pods, func(i, j int) bool {
		ni, ri := rank(&pods[i])
		nj, rj := rank(&pods[j])
		switch {
		case ni != nj:
			return ni
		case ri != rj:
			return ri > rj
		}
		return pods[i].Name < pods[j].Name
	})
}

// workloadSelector resolves "kind/name" to the label selector of its pods. It
// understands spec.selector of Deployments, StatefulSets, DaemonSets,
// ReplicaSets and Jobs (a LabelSelector) and of Services (a plain label map).
func (ks *k8sServer) workloadSelector(ctx context.Context, workload, namespace string) (string, error) {
	kind, name, _ := strings.Cut(workload, "/")
	res, err := ks.cluster.ResolveKind(ctx, kind)
	if err != nil {
		return "", err
	}
	obj, err := ks.cluster.Object(ctx, GetRequest{Resource: res, Name: name, Namespace: namespace})
	if err != nil {
		return "", err
	}
	raw, _, _ := unstructured.NestedMap(obj.Object, "spec", "selector")
	if len(raw) == 0 {
		return "", fmt.Errorf("%s %q has no spec.selector; pass label_selector instead", res.Kind, name)
	}
	var ls metav1.LabelSelector
	if _, structured := raw["matchLabels"]; structured || raw["matchExpressions"] != nil {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &ls); err != nil {
			return "", fmt.Errorf("reading selector of %s %q: %w", res.Kind, name, err)
		}
	} else {
		ls.MatchLabels = map[string]string{}
		for k, v := range raw {
			s, ok := v.(string)
			if !ok {
				return "", fmt.Errorf("%s %q has an unsupported selector", res.Kind, name)
			}
			ls.MatchLabels[k] = s
		}
	}
	sel, err := metav1.LabelSelectorAsSelector(&ls)
	if err != nil {
		return "", fmt.Errorf("reading selector of %s %q: %w", res.Kind, name, err)
	}
	if sel.Empty() {
		return "", fmt.Errorf("%s %q has an empty selector; pass label_selector instead", res.Kind, name)
	}
	return sel.String(), nil
}

// podsMatching lists the pods for a label selector, unhealthy first.
func (ks *k8sServer) podsMatching(ctx context.Context, namespace, selector string) ([]corev1.Pod, error) {
	res, err := ks.cluster.ResolveKind(ctx, "pods")
	if err != nil {
		return nil, err
	}
	list, err := ks.cluster.ObjectList(ctx, GetRequest{Resource: res, Namespace: namespace, LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	pods := make([]corev1.Pod, 0, len(list.Items))
	for i := range list.Items {
		var p corev1.Pod
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &p); err != nil {
			return nil, fmt.Errorf("reading pod %q: %w", list.Items[i].GetName(), err)
		}
		pods = append(pods, p)
	}
	unhealthyFirst(pods)
	return pods, nil
}

// onePod fetches a pod by name.
func (ks *k8sServer) onePod(ctx context.Context, namespace, name string) (*corev1.Pod, error) {
	res, err := ks.cluster.ResolveKind(ctx, "pods")
	if err != nil {
		return nil, err
	}
	obj, err := ks.cluster.Object(ctx, GetRequest{Resource: res, Name: name, Namespace: namespace})
	if err != nil {
		return nil, err
	}
	var p corev1.Pod
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &p); err != nil {
		return nil, fmt.Errorf("reading pod %q: %w", name, err)
	}
	return &p, nil
}

// targetsFor lists the containers to read in pod: all of them, the requested
// one, or the only one. Several containers without a choice is an error that
// names them.
func targetsFor(pod *corev1.Pod, args logsArgs) ([]logTarget, error) {
	if args.AllContainers {
		names := containerNames(pod)
		out := make([]logTarget, len(names))
		for i, n := range names {
			out[i] = logTarget{Pod: pod.Name, Container: n}
		}
		return out, nil
	}
	name, err := selectContainer(pod, args.Container)
	if err != nil {
		return nil, err
	}
	return []logTarget{{Pod: pod.Name, Container: name}}, nil
}

// logTargets resolves the arguments to the containers to read, with notes
// about pods that were left out.
func (ks *k8sServer) logTargets(ctx context.Context, args logsArgs) ([]logTarget, []string, error) {
	if args.Pod != "" && !args.AllContainers {
		return []logTarget{{Pod: args.Pod, Container: args.Container}}, nil, nil
	}
	if args.Pod != "" {
		pod, err := ks.onePod(ctx, args.Namespace, args.Pod)
		if err != nil {
			return nil, nil, err
		}
		t, err := targetsFor(pod, args)
		return t, nil, err
	}
	selector := args.LabelSelector
	if args.Workload != "" {
		var err error
		if selector, err = ks.workloadSelector(ctx, args.Workload, args.Namespace); err != nil {
			return nil, nil, err
		}
	}
	pods, err := ks.podsMatching(ctx, args.Namespace, selector)
	if err != nil {
		return nil, nil, err
	}
	if len(pods) == 0 {
		return nil, nil, fmt.Errorf("no pods match selector %q", selector)
	}
	limit := args.MaxPods
	if limit == 0 {
		limit = defaultLogPods
	}
	var notes []string
	if len(pods) > limit {
		notes = append(notes, fmt.Sprintf("%d more pods not shown (max_pods=%d, unhealthy pods first); raise max_pods", len(pods)-limit, limit))
		pods = pods[:limit]
	}
	var targets []logTarget
	for i := range pods {
		t, err := targetsFor(&pods[i], args)
		if err != nil {
			return nil, nil, err
		}
		targets = append(targets, t...)
	}
	return targets, notes, nil
}

// logWindow describes the requested window for the empty-output note.
func logWindow(args logsArgs, tail int64) string {
	switch {
	case args.Since != "":
		return "since=" + args.Since
	case args.Previous:
		return "in the previous instance"
	}
	return fmt.Sprintf("in the newest %d lines", tail)
}

// logsTool describes k8s_get_logs.
func logsTool() *mcp.Tool {
	return &mcp.Tool{
		Name: ToolGetLogs,
		Description: "Reads the newest log lines (never follows). Select targets with exactly one of pod, workload (kind/name, e.g. deployment/web) or label_selector; " +
			"workloads and selectors read up to max_pods pods, unhealthy ones first. Use all_containers=true for every container of the pod(s). " +
			"previous=true reads the last crashed instance. grep filters lines server-side (RE2) and keeps the newest matches among the newest 5000 lines. " +
			"Lines longer than max_line_bytes (default 400, or 240 when several containers are read) are cut and marked; raise it to read longer lines or pass -1 to read them whole.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pod":            map[string]any{"type": "string", "description": "Pod name"},
				"workload":       map[string]any{"type": "string", "description": "Workload as kind/name (deployment, statefulset, daemonset, replicaset, job, service); reads its pods"},
				"label_selector": map[string]any{"type": "string", "description": "Label selector, e.g. app=web; reads the matching pods"},
				"max_pods":       map[string]any{"type": "integer", "minimum": 0, "maximum": maxLogPods, "description": "Most pods to read for workload/label_selector; default 5, unhealthy pods first"},
				"namespace":      map[string]any{"type": "string", "description": "Namespace; defaults to the context namespace"},
				"container":      map[string]any{"type": "string", "description": "Container name; required when a pod has several (init and ephemeral included) unless all_containers is set"},
				"all_containers": map[string]any{"type": "boolean", "description": "Read every container of the pod(s), one labelled section each"},
				"previous":       map[string]any{"type": "boolean", "description": "Logs of the previous container instance"},
				"tail_lines":     map[string]any{"type": "integer", "minimum": 0, "description": "Number of newest lines (per container); 0 or omitted uses the server default (50 when several containers are read)"},
				"since":          map[string]any{"type": "string", "description": "Only logs newer than a duration (90s, 5m) or an RFC 3339 timestamp"},
				"timestamps":     map[string]any{"type": "boolean", "description": "Prefix each line with its timestamp"},
				"grep":           map[string]any{"type": "string", "description": "Keep only lines matching this RE2 regular expression"},
				"max_line_bytes": map[string]any{"type": "integer", "minimum": noLineLimit, "description": "Longest line returned in bytes; longer lines are cut and marked with the bytes removed. Default 400 for one container, 240 when several are read; -1 disables truncation; grep still matches the whole line"},
				"ignore_case":    map[string]any{"type": "boolean", "description": "Case-insensitive grep"},
				"invert":         map[string]any{"type": "boolean", "description": "Keep lines that do not match grep"},
				"format":         formatProperty(),
			},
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
	targets, notes, err := ks.logTargets(ctx, args)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	if len(targets) == 0 {
		return ks.fmt.fail(cur, errors.New("no containers to read")), nil
	}
	multi := len(targets) > 1 || args.AllContainers || args.Pod == ""
	keep := args.TailLines
	if keep == 0 {
		keep = ks.defaultTailLines
		if multi {
			keep = min(keep, multiSectionTail)
		}
	}
	lreq, err := logsArgs{Pod: args.Pod, Namespace: args.Namespace, Previous: args.Previous, Since: args.Since, TailLines: keep}.request()
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	lreq.Timestamps = args.Timestamps
	var re *regexp.Regexp
	if args.Grep != "" {
		re, _ = compileGrep(args.Grep, args.IgnoreCase) // validated by validateLogsArgs
		lreq.TailLines = max(keep, grepScanLines)
	}
	maxLine := lineLimit(args.MaxLineBytes, len(targets))
	budget := ks.maxLogBytes
	if multi {
		budget = max(ks.maxLogBytes/len(targets), minSectionBytes)
	}
	sections := make([]logSection, len(targets))
	for i, t := range targets {
		lreq.Pod, lreq.Container = t.Pod, t.Container
		res, err := ks.cluster.Logs(ctx, lreq)
		if err != nil {
			if !multi {
				return ks.fmt.fail(cur, err), nil
			}
			sections[i] = logSection{Pod: t.Pod, Container: t.Container, Error: err.Error()}
			continue
		}
		sec := logSection{Pod: t.Pod, Container: res.Container, Text: res.Text, Truncated: res.Truncated, OmittedBytes: res.OmittedBytes,
			Restarts: res.Restarts, LastTermination: res.LastTermination}
		if re != nil {
			sec.Text, sec.Matched, sec.Scanned = logFilter(res.Text, re, args.Invert, keep)
		}
		sec.Text = truncateLines(sec.Text, maxLine)
		if multi {
			text, omitted := truncateLogTail(sec.Text, budget)
			sec.Text, sec.Truncated, sec.OmittedBytes = text, sec.Truncated || omitted > 0, sec.OmittedBytes+omitted
		}
		sections[i] = sec
	}
	ns := args.Namespace
	if ns == "" {
		ns = cur.Namespace
	}
	window := logWindow(args, keep)
	if !multi {
		sec := sections[0]
		text := renderLogs(LogResult{Container: sec.Container, Text: sec.Text, Truncated: sec.Truncated, OmittedBytes: sec.OmittedBytes,
			Restarts: sec.Restarts, LastTermination: sec.LastTermination}, args.Previous, re != nil, window)
		if re != nil {
			text = fmt.Sprintf("[grep: %d of %d scanned lines matched]\n%s", sec.Matched, sec.Scanned, text)
		}
		data := LogResult{Container: sec.Container, Text: sec.Text, Truncated: sec.Truncated, OmittedBytes: sec.OmittedBytes,
			Restarts: sec.Restarts, LastTermination: sec.LastTermination}
		out, err := ks.fmt.okLimit(format, cur, ns, text, data, noLimit)
		if err != nil {
			return ks.fmt.fail(cur, err), nil
		}
		return out, nil
	}
	out, err := ks.fmt.okLimit(format, cur, ns, renderSections(sections, notes, args, re != nil, window), logsData{Sections: sections, Notes: notes}, noLimit)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	return out, nil
}

// renderSections renders multi-container output as labelled sections.
func renderSections(sections []logSection, notes []string, args logsArgs, grepped bool, window string) string {
	blocks := make([]string, 0, len(sections)+1)
	for _, sec := range sections {
		var b strings.Builder
		fmt.Fprintf(&b, "==> %s/%s <==", sec.Pod, sec.Container)
		if grepped && sec.Error == "" {
			fmt.Fprintf(&b, " [grep: %d of %d scanned lines matched]", sec.Matched, sec.Scanned)
		}
		b.WriteString("\n")
		if sec.Error != "" {
			b.WriteString("(error: " + sec.Error + ")")
		} else {
			b.WriteString(strings.TrimRight(renderLogs(LogResult{Container: sec.Container, Text: sec.Text, Truncated: sec.Truncated,
				OmittedBytes: sec.OmittedBytes, Restarts: sec.Restarts, LastTermination: sec.LastTermination}, args.Previous, grepped, window), "\n"))
		}
		blocks = append(blocks, b.String())
	}
	for _, n := range notes {
		blocks = append(blocks, "("+n+")")
	}
	return strings.Join(blocks, "\n\n")
}
