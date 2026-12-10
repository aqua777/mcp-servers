package k8s

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"
)

// This file holds the token-efficient renderings used by the text format:
// tab-separated tables, cleaned YAML for objects, curated Pod and Node
// summaries and grouped events. See docs/k8s-mcp-usability-review.md section 3.7
// for the measurements behind these choices.

// tsvCell makes s safe for one tab-separated cell.
func tsvCell(s string) string {
	if !strings.ContainsAny(s, "\t\n\r") {
		return s
	}
	return strings.NewReplacer("\t", " ", "\r", "", "\n", " ").Replace(s)
}

// tsvRows renders rows as tab-separated lines. Unlike alignRows it spends no
// tokens on padding.
func tsvRows(rows [][]string) string {
	lines := make([]string, len(rows))
	for i, row := range rows {
		cells := make([]string, len(row))
		for j, c := range row {
			cells[j] = tsvCell(c)
		}
		lines[i] = strings.Join(cells, "\t")
	}
	return strings.Join(lines, "\n")
}

// noneValue is what kubectl prints for an empty cell.
const noneValue = "<none>"

// isNodeColumn reports whether a column holds node names that share a domain
// suffix worth stripping.
func isNodeColumn(name string) bool {
	n := strings.ToLower(name)
	return n == "node" || n == "nominated node"
}

// commonDomainSuffix returns the longest suffix, starting at a dot, that every
// cell shares, or "" when there is none (or fewer than two cells).
func commonDomainSuffix(cells []string) string {
	if len(cells) < 2 {
		return ""
	}
	suffix := cells[0]
	for _, c := range cells[1:] {
		for !strings.HasSuffix(c, suffix) {
			if suffix == "" {
				return ""
			}
			suffix = suffix[1:]
		}
	}
	i := strings.Index(suffix, ".")
	if i < 0 {
		return ""
	}
	return suffix[i:]
}

// shortNodeName drops the domain of a cloud-internal node name
// (ip-10-5-1-2.us-west-2.compute.internal becomes ip-10-5-1-2). Other names,
// including IP addresses (all-digit first label) and public domains, are
// returned unchanged.
func shortNodeName(name string) string {
	short, _, found := strings.Cut(name, ".")
	if !found || short == "" || !strings.HasSuffix(name, ".internal") || strings.Trim(short, "0123456789") == "" {
		return name
	}
	return short
}

// compactTable selects the columns shown for a Table and returns the rows. In
// summary mode only priority-0 columns are shown (kubectl's default); in wide
// mode all columns are. Columns whose every cell is "<none>" are dropped in
// both modes. Shared domain suffixes of node columns are stripped and returned
// as notes.
func compactTable(t *Table, wide bool) (rows [][]string, notes []string) {
	cells := make([][]string, len(t.Rows))
	for r, row := range t.Rows {
		cells[r] = make([]string, len(t.Columns))
		for c := range t.Columns {
			if c < len(row.Cells) {
				cells[r][c] = fmt.Sprint(row.Cells[c])
			}
		}
	}
	var keep []int
	for c, col := range t.Columns {
		if !wide && col.Priority > 0 {
			continue
		}
		allNone := len(cells) > 0
		for r := range cells {
			if cells[r][c] != noneValue {
				allNone = false
				break
			}
		}
		if allNone {
			continue
		}
		keep = append(keep, c)
	}
	suffixes := map[int]string{}
	for _, c := range keep {
		if !isNodeColumn(t.Columns[c].Name) {
			continue
		}
		column := make([]string, len(cells))
		for r := range cells {
			column[r] = cells[r][c]
		}
		if s := commonDomainSuffix(column); s != "" {
			suffixes[c] = s
			notes = append(notes, fmt.Sprintf("%s: suffix %q stripped", strings.ToUpper(t.Columns[c].Name), s))
		}
	}
	header := make([]string, len(keep))
	for i, c := range keep {
		header[i] = strings.ToUpper(t.Columns[c].Name)
	}
	rows = append(rows, header)
	for r := range cells {
		out := make([]string, len(keep))
		for i, c := range keep {
			out[i] = strings.TrimSuffix(cells[r][c], suffixes[c])
		}
		rows = append(rows, out)
	}
	return rows, notes
}

// ---- cleaned YAML -----------------------------------------------------------

// summaryDropKeys are keys that carry no troubleshooting value in a summary.
var summaryDropKeys = map[string]bool{
	"resourceVersion": true, "uid": true, "generation": true, "observedGeneration": true,
	"lastProbeTime": true, "containerID": true, "imageID": true, "allocatedResources": true,
	"hostIPs": true, "podIPs": true, "recursiveReadOnly": true, "blockOwnerDeletion": true,
	"controller": true, "terminationMessagePath": true, "terminationMessagePolicy": true,
	"defaultMode": true,
}

// summaryDefaults are key/value pairs that merely restate Kubernetes defaults.
var summaryDefaults = map[string]any{
	"dnsPolicy": "ClusterFirst", "enableServiceLinks": true, "preemptionPolicy": "PreemptLowerPriority",
	"schedulerName": "default-scheduler", "restartPolicy": "Always", "scheme": "HTTP", "protocol": "TCP",
	"terminationGracePeriodSeconds": int64(30), "priority": int64(0), "successThreshold": int64(1),
}

// summaryDropAnnotationPrefixes are annotation prefixes that are bookkeeping noise.
var summaryDropAnnotationPrefixes = []string{"scaleops.sh/", "karpenter.", "alpha.kubernetes.io/", "node.alpha.kubernetes.io/", "volumes.kubernetes.io/", "csi.volume.kubernetes.io/"}

// cleanForSummary returns a copy of obj without nulls, empty containers,
// identifiers, defaults and bookkeeping annotations. The input is not modified.
func cleanForSummary(obj map[string]any) map[string]any {
	out, _ := cleanValue("", obj).(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func cleanValue(key string, v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, child := range t {
			if summaryDropKeys[k] {
				continue
			}
			if def, ok := summaryDefaults[k]; ok && child == def {
				continue
			}
			if k == "images" && key == "status" {
				continue
			}
			if k == "annotations" {
				child = filterAnnotations(child)
			}
			c := cleanValue(k, child)
			if isEmptyValue(c) {
				continue
			}
			out[k] = c
		}
		return out
	case []any:
		out := make([]any, 0, len(t))
		for _, item := range t {
			if isNoiseListItem(key, item) {
				continue
			}
			if c := cleanValue(key, item); !isEmptyValue(c) {
				out = append(out, c)
			}
		}
		return out
	}
	return v
}

func filterAnnotations(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := map[string]any{}
	for k, val := range m {
		drop := false
		for _, p := range summaryDropAnnotationPrefixes {
			if strings.HasPrefix(k, p) {
				drop = true
				break
			}
		}
		if !drop {
			out[k] = val
		}
	}
	return out
}

// isNoiseListItem reports whether a list entry is the injected service account
// volume or a default toleration.
func isNoiseListItem(key string, item any) bool {
	m, ok := item.(map[string]any)
	if !ok {
		return false
	}
	switch key {
	case "volumes", "volumeMounts":
		name, _ := m["name"].(string)
		return strings.HasPrefix(name, "kube-api-access-")
	case "tolerations":
		k, _ := m["key"].(string)
		return strings.HasPrefix(k, "node.kubernetes.io/") && m["operator"] == "Exists" && m["effect"] == "NoExecute"
	}
	return false
}

func isEmptyValue(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case map[string]any:
		return len(t) == 0
	case []any:
		return len(t) == 0
	}
	return false
}

// toYAML renders v as YAML; an encoding failure falls back to the Go syntax.
func toYAML(v any) string {
	b, err := yaml.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return strings.TrimRight(string(b), "\n")
}

// ---- curated summaries ------------------------------------------------------

const omittedHint = "use output=full for everything"

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func quantities(rl corev1.ResourceList) string {
	if len(rl) == 0 {
		return "none"
	}
	names := make([]string, 0, len(rl))
	for n, q := range rl {
		if q.IsZero() && strings.HasPrefix(string(n), "hugepages-") {
			continue
		}
		names = append(names, string(n))
	}
	if len(names) == 0 {
		return "none"
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, n := range names {
		q := rl[corev1.ResourceName(n)]
		parts[i] = n + "=" + humanQuantity(n, q)
	}
	return strings.Join(parts, " ")
}

// humanQuantity prints byte-like quantities in Gi or Mi, exactly when the value
// is a whole number of that unit and with one decimal otherwise. Everything
// else is printed as is.
func humanQuantity(name string, q resource.Quantity) string {
	if name != "memory" && name != "ephemeral-storage" {
		return q.String()
	}
	b := q.Value()
	switch {
	case b >= 1<<30 && b%(1<<30) == 0:
		return fmt.Sprintf("%dGi", b>>30)
	case b >= 1<<20 && b%(1<<20) == 0:
		return fmt.Sprintf("%dMi", b>>20)
	case b >= 1<<20:
		return fmt.Sprintf("%.1fMi", float64(b)/(1<<20))
	}
	return q.String()
}

func containerStateText(cs corev1.ContainerStatus) string {
	switch {
	case cs.State.Running != nil:
		return "running since " + ts(cs.State.Running.StartedAt.Time)
	case cs.State.Waiting != nil:
		w := cs.State.Waiting
		s := "waiting " + w.Reason
		if w.Message != "" {
			s += " (" + w.Message + ")"
		}
		return s
	case cs.State.Terminated != nil:
		t := cs.State.Terminated
		return fmt.Sprintf("terminated %s exit=%d at %s", t.Reason, t.ExitCode, ts(t.FinishedAt.Time))
	}
	return "unknown"
}

// probePath returns path with exactly one leading slash, or "" for an empty path.
func probePath(path string) string {
	if path == "" {
		return ""
	}
	return "/" + strings.TrimLeft(path, "/")
}

// probeText renders a probe as an indented line: kind, target ("GET :<port>/<path>",
// "tcp", "exec" or "grpc") and timing.
func probeText(kind string, p *corev1.Probe) string {
	if p == nil {
		return ""
	}
	var target string
	switch {
	case p.HTTPGet != nil:
		target = "GET :" + p.HTTPGet.Port.String() + probePath(p.HTTPGet.Path)
	case p.TCPSocket != nil:
		target = "tcp :" + p.TCPSocket.Port.String()
	case p.Exec != nil:
		target = "exec " + strings.Join(p.Exec.Command, " ")
	case p.GRPC != nil:
		target = fmt.Sprintf("grpc :%d", p.GRPC.Port)
	default:
		target = "custom"
	}
	return fmt.Sprintf("    %s: %s every %ds timeout %ds fail>=%d", kind, target, p.PeriodSeconds, p.TimeoutSeconds, p.FailureThreshold)
}

// summarizeLabels shows the app.kubernetes.io/* and app labels and counts the rest.
func summarizeLabels(labels map[string]string) string {
	var shown []string
	hidden := 0
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == "app" || strings.HasPrefix(k, "app.kubernetes.io/") {
			shown = append(shown, k+"="+labels[k])
		} else {
			hidden++
		}
	}
	s := strings.Join(shown, ",")
	if hidden > 0 {
		s += fmt.Sprintf(" (+%d more labels)", hidden)
	}
	if s == "" {
		return "none"
	}
	return s
}

// containerLines renders one container: image, state when a status is known,
// last termination, resources, probes and ports.
func containerLines(c corev1.Container, st *corev1.ContainerStatus) []string {
	head := fmt.Sprintf("  %s  image=%s", c.Name, c.Image)
	if st != nil {
		head += fmt.Sprintf("  ready=%t restarts=%d  %s", st.Ready, st.RestartCount, containerStateText(*st))
	}
	lines := []string{head}
	if st != nil {
		if lt := st.LastTerminationState.Terminated; lt != nil {
			hint := ""
			if st.RestartCount > 0 {
				hint = "  -> k8s_get_logs previous=true"
			}
			lines = append(lines, fmt.Sprintf("    last terminated: %s exit=%d at %s%s", lt.Reason, lt.ExitCode, ts(lt.FinishedAt.Time), hint))
		}
	}
	lines = append(lines, fmt.Sprintf("    requests: %s  limits: %s", quantities(c.Resources.Requests), quantities(c.Resources.Limits)))
	for _, p := range []string{probeText("liveness", c.LivenessProbe), probeText("readiness", c.ReadinessProbe), probeText("startup", c.StartupProbe)} {
		if p != "" {
			lines = append(lines, p)
		}
	}
	if len(c.Ports) > 0 {
		ports := make([]string, len(c.Ports))
		for i, p := range c.Ports {
			ports[i] = fmt.Sprintf("%s:%d/%s", p.Name, p.ContainerPort, p.Protocol)
		}
		lines = append(lines, "    ports: "+strings.Join(ports, ","))
	}
	return lines
}

// renderPodSummary is the curated describe view of a Pod.
func renderPodSummary(pod *corev1.Pod) string {
	owner := "none"
	if len(pod.OwnerReferences) > 0 {
		owner = pod.OwnerReferences[0].Kind + "/" + pod.OwnerReferences[0].Name
	}
	var conds []string
	for _, c := range pod.Status.Conditions {
		conds = append(conds, string(c.Type)+"="+string(c.Status))
	}
	lines := []string{
		fmt.Sprintf("Pod %s/%s", pod.Namespace, pod.Name),
		fmt.Sprintf("Owner: %s  Node: %s  IP: %s  QoS: %s  Created: %s", owner, shortNodeName(pod.Spec.NodeName), pod.Status.PodIP, pod.Status.QOSClass, ts(pod.CreationTimestamp.Time)),
		fmt.Sprintf("Phase: %s  Conditions: %s", pod.Status.Phase, strings.Join(conds, " ")),
	}
	for _, c := range pod.Status.Conditions {
		if c.Status != corev1.ConditionTrue && (c.Reason != "" || c.Message != "") {
			lines = append(lines, fmt.Sprintf("  not %s: %s %s", c.Type, c.Reason, c.Message))
		}
	}
	if pod.Status.Reason != "" || pod.Status.Message != "" {
		lines = append(lines, fmt.Sprintf("Status: %s %s", pod.Status.Reason, pod.Status.Message))
	}
	lines = append(lines, "Labels: "+summarizeLabels(pod.Labels))
	status := map[string]corev1.ContainerStatus{}
	for _, cs := range pod.Status.InitContainerStatuses {
		status[cs.Name] = cs
	}
	for _, cs := range pod.Status.ContainerStatuses {
		status[cs.Name] = cs
	}
	section := func(title string, cs []corev1.Container) {
		if len(cs) == 0 {
			return
		}
		lines = append(lines, title+":")
		for _, c := range cs {
			var st *corev1.ContainerStatus
			if v, ok := status[c.Name]; ok {
				st = &v
			}
			lines = append(lines, containerLines(c, st)...)
		}
	}
	section("Init containers", pod.Spec.InitContainers)
	section("Containers", pod.Spec.Containers)
	lines = append(lines, fmt.Sprintf("(omitted: env, args, mounts, volumes, security context, tolerations, annotations; %s)", omittedHint))
	return strings.Join(lines, "\n")
}

// nodeConditionAbnormal reports whether a node condition signals a problem.
func nodeConditionAbnormal(c corev1.NodeCondition) bool {
	if c.Type == corev1.NodeReady {
		return c.Status != corev1.ConditionTrue
	}
	return c.Status != corev1.ConditionFalse
}

// renderNodeSummary is the curated describe view of a Node.
func renderNodeSummary(n *corev1.Node) string {
	lb := n.Labels
	owner := ""
	if len(n.OwnerReferences) > 0 {
		owner = n.OwnerReferences[0].Kind + "/" + n.OwnerReferences[0].Name
	}
	conds := make([]string, len(n.Status.Conditions))
	for i, c := range n.Status.Conditions {
		conds[i] = string(c.Type) + "=" + string(c.Status)
	}
	taints := "none"
	if len(n.Spec.Taints) > 0 {
		parts := make([]string, len(n.Spec.Taints))
		for i, t := range n.Spec.Taints {
			parts[i] = fmt.Sprintf("%s=%s:%s", t.Key, t.Value, t.Effect)
		}
		taints = strings.Join(parts, ",")
	}
	ni := n.Status.NodeInfo
	lines := []string{
		"Node " + n.Name,
		fmt.Sprintf("Type: %s  Zone: %s  OS: %s  Kubelet: %s  Runtime: %s", lb["node.kubernetes.io/instance-type"], lb["topology.kubernetes.io/zone"], ni.OSImage, ni.KubeletVersion, ni.ContainerRuntimeVersion),
		fmt.Sprintf("Owner: %s  Created: %s  Unschedulable: %t", owner, ts(n.CreationTimestamp.Time), n.Spec.Unschedulable),
		"Capacity: " + quantities(n.Status.Capacity),
		"Allocatable: " + quantities(n.Status.Allocatable),
		"Conditions: " + strings.Join(conds, " "),
	}
	for _, c := range n.Status.Conditions {
		if nodeConditionAbnormal(c) {
			lines = append(lines, fmt.Sprintf("  abnormal %s: %s %s", c.Type, c.Reason, c.Message))
		}
	}
	lines = append(lines, "Taints: "+taints)
	var pools []string
	for _, k := range []string{"karpenter.sh/nodepool", "qualtrics.com/pool", "qualtrics.com/workload-type", "karpenter.sh/capacity-type"} {
		if v, ok := lb[k]; ok {
			pools = append(pools, k+"="+v)
		}
	}
	if len(pools) > 0 {
		lines = append(lines, "Pool: "+strings.Join(pools, " "))
	}
	lines = append(lines, fmt.Sprintf("(omitted: %d cached images, %d labels, %d annotations, addresses; %s)", len(n.Status.Images), len(n.Labels), len(n.Annotations), omittedHint))
	return strings.Join(lines, "\n")
}

// summarizeObject returns the curated text for Pods, Nodes and the workload
// kinds (Deployment, StatefulSet, DaemonSet, Job, CronJob) and cleaned YAML for
// every other kind.
func summarizeObject(obj map[string]any) string {
	kind, _ := obj["kind"].(string)
	apiVersion, _ := obj["apiVersion"].(string)
	conv := runtime.DefaultUnstructuredConverter
	switch kind + "|" + apiVersion {
	case "Pod|v1":
		var o corev1.Pod
		if conv.FromUnstructured(obj, &o) == nil {
			return renderPodSummary(&o)
		}
	case "Node|v1":
		var o corev1.Node
		if conv.FromUnstructured(obj, &o) == nil {
			return renderNodeSummary(&o)
		}
	case "Deployment|apps/v1":
		var o appsv1.Deployment
		if conv.FromUnstructured(obj, &o) == nil {
			return renderDeploymentSummary(&o)
		}
	case "StatefulSet|apps/v1":
		var o appsv1.StatefulSet
		if conv.FromUnstructured(obj, &o) == nil {
			return renderStatefulSetSummary(&o)
		}
	case "DaemonSet|apps/v1":
		var o appsv1.DaemonSet
		if conv.FromUnstructured(obj, &o) == nil {
			return renderDaemonSetSummary(&o)
		}
	case "Job|batch/v1":
		var o batchv1.Job
		if conv.FromUnstructured(obj, &o) == nil {
			return renderJobSummary(&o)
		}
	case "CronJob|batch/v1":
		var o batchv1.CronJob
		if conv.FromUnstructured(obj, &o) == nil {
			return renderCronJobSummary(&o)
		}
	}
	return toYAML(cleanForSummary(obj)) + "\n# summary view: nulls, defaults, ids and bookkeeping annotations omitted; " + omittedHint
}

// ---- events -----------------------------------------------------------------

var (
	ipRe      = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`)
	uuidRe    = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	jobPodRe  = regexp.MustCompile(`-\d{6,}-[a-z0-9]{5}\b`)
	rsPodRe   = regexp.MustCompile(`-([a-z0-9]{8,10})-[a-z0-9]{5}\b`)
	cronJobRe = regexp.MustCompile(`-\d{6,}\b`)
)

// normalizeMessage replaces volatile tokens (IP addresses with ports, UUIDs and
// the generated suffixes of Job and ReplicaSet pod names) so events that differ
// only by those tokens fall into one group.
func normalizeMessage(m string) string {
	m = ipRe.ReplaceAllString(m, "<ip>")
	m = uuidRe.ReplaceAllString(m, "<uuid>")
	m = jobPodRe.ReplaceAllString(m, "-<id>")
	m = rsPodRe.ReplaceAllStringFunc(m, func(s string) string {
		if strings.ContainsAny(s, "0123456789") {
			return "-<id>"
		}
		return s
	})
	return cronJobRe.ReplaceAllString(m, "-<id>")
}

// eventGroup collapses events that share type, reason and normalized message.
// Message is the most recent raw message; Varies is set when the raw messages
// of the group differ.
type eventGroup struct {
	Type    string   `json:"type"`
	Reason  string   `json:"reason"`
	Message string   `json:"message"`
	Varies  bool     `json:"varies,omitempty"`
	Count   int32    `json:"count"`
	First   string   `json:"first"`
	Last    string   `json:"last"`
	Objects []string `json:"objects"`
}

// eventFirstTime returns the earliest timestamp an event carries.
func eventFirstTime(e *corev1.Event) time.Time {
	for _, t := range []time.Time{e.FirstTimestamp.Time, e.EventTime.Time, e.LastTimestamp.Time} {
		if !t.IsZero() {
			return t
		}
	}
	return e.CreationTimestamp.Time
}

// groupEvents groups events by type, reason and message, most frequent first.
func groupEvents(events []corev1.Event) []eventGroup {
	idx := map[string]int{}
	var groups []eventGroup
	var firsts, lasts []time.Time
	for i := range events {
		e := &events[i]
		key := e.Type + "\x00" + e.Reason + "\x00" + normalizeMessage(e.Message)
		obj := e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name
		g, ok := idx[key]
		if !ok {
			idx[key] = len(groups)
			groups = append(groups, eventGroup{Type: e.Type, Reason: e.Reason})
			firsts = append(firsts, eventFirstTime(e))
			lasts = append(lasts, eventTime(e))
			g = len(groups) - 1
		}
		groups[g].Count += max(e.Count, 1)
		if t := eventFirstTime(e); t.Before(firsts[g]) {
			firsts[g] = t
		}
		if groups[g].Message != e.Message {
			groups[g].Varies = groups[g].Message != ""
		}
		if t := eventTime(e); !t.Before(lasts[g]) {
			lasts[g] = t
			groups[g].Message = e.Message
		}
		if !contains(groups[g].Objects, obj) {
			groups[g].Objects = append(groups[g].Objects, obj)
		}
	}
	for i := range groups {
		groups[i].First, groups[i].Last = ts(firsts[i]), ts(lasts[i])
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].Count != groups[j].Count {
			return groups[i].Count > groups[j].Count
		}
		return groups[i].Last > groups[j].Last
	})
	return groups
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// renderEventGroups renders groups as a tab-separated table.
func renderEventGroups(groups []eventGroup) string {
	if len(groups) == 0 {
		return "no events found"
	}
	rows := [][]string{{"COUNT", "FIRST", "LAST", "TYPE", "REASON", "OBJECTS", "MESSAGE"}}
	for _, g := range groups {
		objs := strings.Join(g.Objects[:min(len(g.Objects), 2)], ", ")
		if len(g.Objects) > 2 {
			objs += fmt.Sprintf(" +%d more", len(g.Objects)-2)
		}
		msg := g.Message
		if g.Varies {
			msg += " [varies; latest shown]"
		}
		rows = append(rows, []string{fmt.Sprint(g.Count), g.First, g.Last, g.Type, g.Reason, objs, msg})
	}
	return tsvRows(rows)
}

// describeInlineEvents is how many events describe lists one by one; longer
// lists are grouped.
const describeInlineEvents = 5

// renderDescribeEvents lists up to describeInlineEvents events as a timeline
// and groups longer lists, pointing to k8s_get_events for the full timeline.
func renderDescribeEvents(events []corev1.Event) string {
	if len(events) <= describeInlineEvents {
		return renderEvents(events)
	}
	groups := groupEvents(events)
	return fmt.Sprintf("%s\n(%d events grouped into %d; k8s_get_events group_by=none for the timeline)", renderEventGroups(groups), len(events), len(groups))
}

// newestEvents keeps the newest limit events of an ascending list and reports
// how many older ones were dropped. limit <= 0 keeps everything.
func newestEvents(events []corev1.Event, limit int) ([]corev1.Event, int) {
	if limit <= 0 || len(events) <= limit {
		return events, 0
	}
	return events[len(events)-limit:], len(events) - limit
}
