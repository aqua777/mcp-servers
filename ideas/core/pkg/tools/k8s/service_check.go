package k8s

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// Finding severities, ordered from worst to least.
const (
	severityProblem = "problem"
	severityWarning = "warning"
	severityInfo    = "info"
)

// Service check verdicts.
const (
	serviceOK       = "OK"
	serviceDegraded = "DEGRADED"
	serviceBroken   = "BROKEN"
)

const (
	// serviceNameLabel labels the EndpointSlices of a Service with its name.
	serviceNameLabel = "kubernetes.io/service-name"
	// maxServiceCheckPods caps the pod lines of a rendered check.
	maxServiceCheckPods = 20
	// maxReasonPods caps the pods named in a finding.
	maxReasonPods = 3
	// maxUnscheduledText caps the scheduling reason and message of a pod.
	maxUnscheduledText = 120
	// headlessClusterIP is the clusterIP of a headless Service.
	headlessClusterIP = corev1.ClusterIPNone
)

// serviceCheckArgs are the k8s_service_check arguments.
type serviceCheckArgs struct {
	Service   string `json:"service"`
	Namespace string `json:"namespace"`
	Format    string `json:"format"`
}

// serviceFinding is one diagnosis line.
type serviceFinding struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// servicePort is one port of a Service.
type servicePort struct {
	Name       string `json:"name,omitempty"`
	Port       int32  `json:"port"`
	TargetPort string `json:"target_port"`
	Protocol   string `json:"protocol"`
}

// serviceSummary is the identifying part of a Service.
type serviceSummary struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Type      string            `json:"type"`
	ClusterIP string            `json:"cluster_ip,omitempty"`
	Selector  map[string]string `json:"selector,omitempty"`
	Ports     []servicePort     `json:"ports,omitempty"`
}

// sliceSummary counts EndpointSlice endpoints.
type sliceSummary struct {
	Slices      int `json:"slices"`
	Ready       int `json:"ready"`
	NotReady    int `json:"not_ready"`
	Terminating int `json:"terminating"`
}

// podReadiness is one selected pod; Reason is set when the pod is not ready.
type podReadiness struct {
	Name   string `json:"name"`
	Phase  string `json:"phase"`
	Ready  bool   `json:"ready"`
	Reason string `json:"reason,omitempty"`
}

// serviceCheck is the result of checkService.
type serviceCheck struct {
	Verdict  string           `json:"verdict"`
	Findings []serviceFinding `json:"findings"`
	Service  serviceSummary   `json:"service"`
	Slices   sliceSummary     `json:"slices"`
	Pods     []podReadiness   `json:"pods"`
}

// serviceReads carries the errors of the reads that gather the slices and
// pods; a failed read turns into a warning and its findings are skipped.
type serviceReads struct {
	slicesErr error
	podsErr   error
	// namespacePods are all pods in the Service's namespace; read only when
	// the selector matched no pods. nil otherwise.
	namespacePods []corev1.Pod
	// namespacePodsErr is the error of that read, or nil.
	namespacePodsErr error
}

// maxNearMissFindings caps the near-miss findings of a no-match selector.
const maxNearMissFindings = 3

// validateServiceCheckArgs requires a valid service name and a valid optional
// namespace; errors have reason InvalidArgument.
func validateServiceCheckArgs(a serviceCheckArgs) (err error) {
	defer func() { err = invalidArgument(err) }()
	if err := validateName("service", a.Service); err != nil {
		return err
	}
	return validateOptionalName("namespace", a.Namespace)
}

// summarizeService extracts the identifying fields of svc.
func summarizeService(svc *corev1.Service) serviceSummary {
	sum := serviceSummary{
		Name: svc.Name, Namespace: svc.Namespace, Type: string(svc.Spec.Type),
		ClusterIP: svc.Spec.ClusterIP, Selector: svc.Spec.Selector,
	}
	if sum.Type == "" {
		sum.Type = string(corev1.ServiceTypeClusterIP)
	}
	for _, p := range svc.Spec.Ports {
		target := targetPortOf(p)
		sum.Ports = append(sum.Ports, servicePort{Name: p.Name, Port: p.Port, TargetPort: target.String(), Protocol: string(portProtocol(p.Protocol))})
	}
	return sum
}

// portProtocol returns the protocol, TCP when unset.
func portProtocol(p corev1.Protocol) corev1.Protocol {
	if p == "" {
		return corev1.ProtocolTCP
	}
	return p
}

// targetPortOf returns the port's target; an unset target means the port itself.
func targetPortOf(p corev1.ServicePort) intstr.IntOrString {
	if p.TargetPort.Type == intstr.Int && p.TargetPort.IntVal == 0 && p.TargetPort.StrVal == "" {
		return intstr.FromInt32(p.Port)
	}
	return p.TargetPort
}

// summarizeSlices counts the endpoints of slices by condition. An endpoint
// without a ready condition counts as ready.
func summarizeSlices(items []discoveryv1.EndpointSlice) sliceSummary {
	sum := sliceSummary{Slices: len(items)}
	for i := range items {
		for _, ep := range items[i].Endpoints {
			switch {
			case ep.Conditions.Terminating != nil && *ep.Conditions.Terminating:
				sum.Terminating++
			case ep.Conditions.Ready == nil || *ep.Conditions.Ready:
				sum.Ready++
			default:
				sum.NotReady++
			}
		}
	}
	return sum
}

// podNotReadyReason returns the first reason pod is not ready: not scheduled,
// a waiting or terminated container reason, the Ready condition's reason, or
// "not ready".
func podNotReadyReason(pod *corev1.Pod) string {
	if pod.Spec.NodeName == "" {
		for _, c := range pod.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason != "" {
				return "not scheduled: " + truncateText(c.Reason+": "+strings.Join(strings.Fields(c.Message), " "), maxUnscheduledText)
			}
		}
		return "not scheduled"
	}
	statuses := append(slices.Clone(pod.Status.InitContainerStatuses), pod.Status.ContainerStatuses...)
	for _, st := range statuses {
		if w := st.State.Waiting; w != nil && w.Reason != "" {
			return w.Reason
		}
	}
	for _, st := range statuses {
		if t := st.State.Terminated; t != nil && t.Reason != "" && !podReady(pod) {
			return t.Reason
		}
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status != corev1.ConditionTrue && c.Reason != "" {
			return c.Reason
		}
	}
	return "not ready"
}

// readinessOf summarizes pods, ordered by name.
func readinessOf(pods []corev1.Pod) []podReadiness {
	out := make([]podReadiness, len(pods))
	for i := range pods {
		out[i] = podReadiness{Name: pods[i].Name, Phase: string(pods[i].Status.Phase), Ready: podReady(&pods[i])}
		if !out[i].Ready {
			out[i].Reason = podNotReadyReason(&pods[i])
		}
	}
	slices.SortStableFunc(out, func(a, b podReadiness) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// declaresPort reports whether any pod declares a container port matching target.
func declaresPort(pods []corev1.Pod, target intstr.IntOrString) bool {
	match := func(p corev1.ContainerPort) bool {
		if target.Type == intstr.String {
			return p.Name == target.StrVal
		}
		return p.ContainerPort == target.IntVal
	}
	for i := range pods {
		containers := slices.Clone(pods[i].Spec.Containers)
		for _, c := range pods[i].Spec.InitContainers {
			if isSidecar(&c) {
				containers = append(containers, c)
			}
		}
		for _, c := range containers {
			if slices.ContainsFunc(c.Ports, match) {
				return true
			}
		}
	}
	return false
}

// truncateText cuts s to at most n bytes of runes, ending in "..." when cut.
func truncateText(s string, n int) string {
	s = strings.TrimSuffix(strings.TrimSpace(s), ":")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-3]) + "..."
}

// reasonList names up to maxReasonPods not-ready pods with their reasons.
func reasonList(pods []podReadiness) string {
	var parts []string
	for _, p := range pods {
		if !p.Ready {
			parts = append(parts, p.Name+": "+p.Reason)
		}
	}
	more := ""
	if len(parts) > maxReasonPods {
		more = fmt.Sprintf("; +%d more", len(parts)-maxReasonPods)
		parts = parts[:maxReasonPods]
	}
	return strings.Join(parts, "; ") + more
}

// podFindings reports the readiness and port findings of the selected pods.
func podFindings(svc *corev1.Service, pods []corev1.Pod, readiness []podReadiness) []serviceFinding {
	sel := labels.FormatLabels(svc.Spec.Selector)
	if len(pods) == 0 {
		return []serviceFinding{{severityProblem, fmt.Sprintf("selector %s matches no pods in namespace %q", sel, svc.Namespace)}}
	}
	var out []serviceFinding
	ready := 0
	for _, p := range readiness {
		if p.Ready {
			ready++
		}
	}
	switch {
	case ready == 0:
		out = append(out, serviceFinding{severityProblem, fmt.Sprintf("%d pods match selector %s but none is ready (%s)", len(pods), sel, reasonList(readiness))})
	case ready < len(pods):
		out = append(out, serviceFinding{severityWarning, fmt.Sprintf("%d of %d pods not ready (%s)", len(pods)-ready, len(pods), reasonList(readiness))})
	}
	for _, p := range svc.Spec.Ports {
		target := targetPortOf(p)
		if declaresPort(pods, target) {
			continue
		}
		label := fmt.Sprintf("port %d", p.Port)
		if p.Name != "" {
			label = fmt.Sprintf("port %q (%d)", p.Name, p.Port)
		}
		if target.Type == intstr.String {
			out = append(out, serviceFinding{severityProblem, fmt.Sprintf("%s: named targetPort %q is not declared by any matching pod", label, target.StrVal)})
		} else {
			out = append(out, serviceFinding{severityWarning, fmt.Sprintf("%s: targetPort %d is not declared as a container port by any matching pod (declaring ports is optional)", label, target.IntVal)})
		}
	}
	return out
}

// severityRank orders severities from worst to least.
func severityRank(s string) int {
	switch s {
	case severityProblem:
		return 0
	case severityWarning:
		return 1
	}
	return 2
}

// verdictOf is BROKEN with any problem, DEGRADED with only warnings, else OK.
func verdictOf(findings []serviceFinding) string {
	verdict := serviceOK
	for _, f := range findings {
		switch f.Severity {
		case severityProblem:
			return serviceBroken
		case severityWarning:
			verdict = serviceDegraded
		}
	}
	return verdict
}

// checkService is a pure function: it compares svc with its EndpointSlices and
// the pods its selector matches and returns the verdict and findings in order
// problem, warning, info. Verdict is BROKEN when any problem exists, DEGRADED
// when only warnings exist, else OK. It makes no API calls.
func checkService(svc *corev1.Service, items []discoveryv1.EndpointSlice, pods []corev1.Pod) serviceCheck {
	return analyzeService(svc, items, pods, serviceReads{})
}

// analyzeService is checkService with the read errors of the handler: a failed
// read adds a warning and skips the findings that depend on its data.
func analyzeService(svc *corev1.Service, items []discoveryv1.EndpointSlice, pods []corev1.Pod, reads serviceReads) serviceCheck {
	c := serviceCheck{Service: summarizeService(svc), Slices: summarizeSlices(items), Findings: []serviceFinding{}, Pods: []podReadiness{}}
	addFindings(&c, svc, pods, reads)
	slices.SortStableFunc(c.Findings, func(a, b serviceFinding) int { return severityRank(a.Severity) - severityRank(b.Severity) })
	c.Verdict = verdictOf(c.Findings)
	return c
}

// addFindings appends the findings of svc to c, in no particular order.
func addFindings(c *serviceCheck, svc *corev1.Service, pods []corev1.Pod, reads serviceReads) {
	add := func(severity, format string, args ...any) {
		c.Findings = append(c.Findings, serviceFinding{severity, fmt.Sprintf(format, args...)})
	}
	if svc.Spec.Type == corev1.ServiceTypeExternalName {
		add(severityInfo, "ExternalName service: a DNS alias to %s; there are no endpoints or pods to check", svc.Spec.ExternalName)
		return
	}
	if svc.Spec.ClusterIP == headlessClusterIP {
		add(severityInfo, "headless service: no virtual IP, DNS returns the ready pod addresses directly")
	}
	if reads.slicesErr != nil {
		add(severityWarning, "could not read EndpointSlices: %s", readReason(reads.slicesErr))
	}
	if len(svc.Spec.Selector) == 0 {
		if reads.slicesErr == nil {
			add(severityInfo, "no selector: endpoints are managed manually (%s)", sliceCounts(c.Slices))
		}
		return
	}
	if reads.podsErr != nil {
		add(severityWarning, "could not read pods: %s", readReason(reads.podsErr))
		return
	}
	c.Pods = readinessOf(pods)
	c.Findings = append(c.Findings, podFindings(svc, pods, c.Pods)...)
	if len(pods) == 0 {
		if reads.namespacePodsErr != nil {
			add(severityWarning, "could not read pods to look for near misses: %s", readReason(reads.namespacePodsErr))
		} else {
			c.Findings = append(c.Findings, selectorMisses(svc.Spec.Selector, svc.Namespace, reads.namespacePods)...)
		}
	}
	readyPods := slices.ContainsFunc(c.Pods, func(p podReadiness) bool { return p.Ready })
	if readyPods && reads.slicesErr == nil && c.Slices.Ready == 0 {
		add(severityWarning, "ready pods exist but the EndpointSlices list no ready endpoints (%s); the endpoint controller may be lagging", sliceCounts(c.Slices))
	}
	readyCount := 0
	for _, p := range c.Pods {
		if p.Ready {
			readyCount++
		}
	}
	if readyCount > 0 && reads.slicesErr == nil && c.Slices.Ready > 0 && readyCount > c.Slices.Ready {
		add(severityWarning, "%d pods are ready but the EndpointSlices list only %d ready endpoints (%s); the endpoint controller may be lagging", readyCount, c.Slices.Ready, sliceCounts(c.Slices))
	}
}

// missingSelectorLabels returns the sorted keys of selector that pod does not
// carry with the required value.
func missingSelectorLabels(selector map[string]string, pod *corev1.Pod) []string {
	var missing []string
	for _, k := range slices.Sorted(maps.Keys(selector)) {
		if !carriesLabel(pod, k, selector[k]) {
			missing = append(missing, k)
		}
	}
	return missing
}

// nearMissFinding renders the finding for pods that match every selector label
// except key.
func nearMissFinding(selector map[string]string, key string, names []string) serviceFinding {
	matched := maps.Clone(selector)
	delete(matched, key)
	slices.Sort(names)
	shown, more := names, ""
	if len(names) > maxReasonPods {
		shown, more = names[:maxReasonPods], fmt.Sprintf(", +%d more", len(names)-maxReasonPods)
	}
	noun := "pods match"
	if len(names) == 1 {
		noun = "pod matches"
	}
	return serviceFinding{severityInfo, fmt.Sprintf("near miss: %d %s all selector labels except %s=%s (%s): %s%s",
		len(names), noun, key, selector[key], labels.FormatLabels(matched), strings.Join(shown, ", "), more)}
}

// selectorMisses explains why selector matches none of pods: pods that miss
// exactly one selector label (one finding per missing label, most pods first,
// at most maxNearMissFindings) and selector labels no pod carries. All
// findings are info; it makes no API calls.
func selectorMisses(selector map[string]string, namespace string, pods []corev1.Pod) []serviceFinding {
	byMissing := map[string][]string{}
	carried := map[string]bool{}
	for i := range pods {
		for k, v := range selector {
			carried[k] = carried[k] || carriesLabel(&pods[i], k, v)
		}
		if missing := missingSelectorLabels(selector, &pods[i]); len(missing) == 1 && len(selector) > 1 {
			byMissing[missing[0]] = append(byMissing[missing[0]], pods[i].Name)
		}
	}
	keys := slices.SortedFunc(maps.Keys(byMissing), func(a, b string) int {
		if d := len(byMissing[b]) - len(byMissing[a]); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	var out []serviceFinding
	for _, k := range keys[:min(len(keys), maxNearMissFindings)] {
		out = append(out, nearMissFinding(selector, k, byMissing[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(selector)) {
		if !carried[k] {
			out = append(out, serviceFinding{severityInfo, fmt.Sprintf("no pod in namespace %q has label %s=%s", namespace, k, selector[k])})
		}
	}
	return out
}

// carriesLabel reports whether pod has label key with value.
func carriesLabel(pod *corev1.Pod, key, value string) bool {
	v, ok := pod.Labels[key]
	return ok && v == value
}

// readReason flattens an error to one line.
func readReason(err error) string {
	return strings.Join(strings.Fields(err.Error()), " ")
}

// sliceCounts renders the slice summary as one phrase.
func sliceCounts(s sliceSummary) string {
	return fmt.Sprintf("%d EndpointSlices, %d ready, %d not ready, %d terminating endpoints", s.Slices, s.Ready, s.NotReady, s.Terminating)
}

// renderServiceCheck renders the verdict line, the findings, the service
// summary, the slice counts and one line per matching pod (capped at 20 with
// "+N more").
func renderServiceCheck(c serviceCheck) string {
	s := c.Service
	lines := []string{fmt.Sprintf("%s: Service %s in namespace %s", c.Verdict, s.Name, s.Namespace)}
	if len(c.Findings) == 0 {
		lines = append(lines, "no findings")
	}
	for _, f := range c.Findings {
		lines = append(lines, fmt.Sprintf("[%s] %s", f.Severity, f.Message))
	}
	head := fmt.Sprintf("type: %s", s.Type)
	if s.ClusterIP != "" {
		head += "  clusterIP: " + s.ClusterIP
	}
	if len(s.Selector) > 0 {
		head += "  selector: " + labels.FormatLabels(s.Selector)
	}
	lines = append(lines, head)
	for _, p := range s.Ports {
		name := ""
		if p.Name != "" {
			name = p.Name + " "
		}
		lines = append(lines, fmt.Sprintf("port: %s%d -> %s/%s", name, p.Port, p.TargetPort, p.Protocol))
	}
	if s.Type != string(corev1.ServiceTypeExternalName) {
		lines = append(lines, "endpoints: "+sliceCounts(c.Slices))
	}
	for i, p := range c.Pods {
		if i == maxServiceCheckPods {
			lines = append(lines, fmt.Sprintf("+%d more pods", len(c.Pods)-maxServiceCheckPods))
			break
		}
		state := "ready"
		if !p.Ready {
			state = "not ready: " + p.Reason
		}
		lines = append(lines, fmt.Sprintf("pod: %s  %s  %s", p.Name, p.Phase, state))
	}
	return strings.Join(lines, "\n")
}

// serviceCheckTool describes k8s_service_check.
func serviceCheckTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        ToolServiceCheck,
		Description: "Diagnoses why a Service does or does not reach pods: compares the Service with its EndpointSlices and the pods its selector matches, and returns a verdict (OK, DEGRADED or BROKEN) with ordered findings",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service":   map[string]any{"type": "string", "description": "Service name"},
				"namespace": map[string]any{"type": "string", "description": "Namespace; defaults to the context namespace"},
				"format":    formatProperty(),
			},
			"required": []string{"service"},
		},
	}
}

// handleServiceCheck reads the Service, its EndpointSlices and the pods
// matching its selector through the Cluster interface, then runs the check. A
// failure to list slices or pods becomes a warning finding.
func (ks *k8sServer) handleServiceCheck(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cur := ks.cluster.Current()
	var args serviceCheckArgs
	if err := decodeArgs(req.Params.Arguments, &args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	if err := validateServiceCheckArgs(args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	format, err := ks.fmt.resolveFormat(args.Format)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	greq, ns, err := ks.resolveObjectRequest(ctx, cur, "services", args.Service, args.Namespace)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	obj, err := ks.cluster.Object(ctx, greq)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	var svc corev1.Service
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &svc); err != nil {
		return ks.fmt.fail(cur, fmt.Errorf("reading Service %q: %w", args.Service, err)), nil
	}
	if svc.Namespace == "" {
		svc.Namespace = ns
	}
	var (
		items []discoveryv1.EndpointSlice
		pods  []corev1.Pod
		reads serviceReads
	)
	if svc.Spec.Type != corev1.ServiceTypeExternalName {
		items, reads.slicesErr = listTyped[discoveryv1.EndpointSlice](ctx, ks.cluster, "endpointslices",
			GetRequest{Namespace: ns, LabelSelector: serviceNameLabel + "=" + svc.Name})
		if len(svc.Spec.Selector) > 0 {
			pods, reads.podsErr = listTyped[corev1.Pod](ctx, ks.cluster, "pods",
				GetRequest{Namespace: ns, LabelSelector: labels.FormatLabels(svc.Spec.Selector)})
			if reads.podsErr == nil && len(pods) == 0 {
				reads.namespacePods, reads.namespacePodsErr = listTyped[corev1.Pod](ctx, ks.cluster, "pods", GetRequest{Namespace: ns})
			}
		}
	}
	check := analyzeService(&svc, items, pods, reads)
	return ks.respond(format, cur, ns, renderServiceCheck(check), check), nil
}
