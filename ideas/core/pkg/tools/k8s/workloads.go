package k8s

import (
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Curated describe summaries for workload kinds: Deployment, StatefulSet,
// DaemonSet, Job and CronJob. They share the container rendering of Pods.

// condition is a kind-independent workload condition.
type condition struct {
	Type, Status, Reason, Message string
}

// negativeConditions are condition types where True means trouble.
var negativeConditions = map[string]bool{"ReplicaFailure": true, "Failed": true, "FailureTarget": true, "Suspended": true}

func (c condition) abnormal() bool {
	if negativeConditions[c.Type] {
		return c.Status == "True"
	}
	return c.Status != "True"
}

// settledReason is the Progressing reason of a finished rollout; it carries no news.
const settledReason = "NewReplicaSetAvailable"

// rollingProgress reports whether c is a Progressing=True condition whose
// reason says a rollout is still under way.
func (c condition) rollingProgress() bool {
	return c.Type == "Progressing" && c.Status == "True" && c.Reason != "" && c.Reason != settledReason
}

// conditionLines renders all conditions on one line and expands abnormal ones
// and rollouts in progress.
func conditionLines(conds []condition) []string {
	if len(conds) == 0 {
		return []string{"Conditions: none"}
	}
	parts := make([]string, len(conds))
	for i, c := range conds {
		parts[i] = c.Type + "=" + c.Status
	}
	lines := []string{"Conditions: " + strings.Join(parts, " ")}
	for _, c := range conds {
		switch {
		case c.abnormal():
			lines = append(lines, fmt.Sprintf("  abnormal %s: %s %s", c.Type, c.Reason, c.Message))
		case c.rollingProgress():
			lines = append(lines, fmt.Sprintf("  %s: %s %s", c.Type, c.Reason, c.Message))
		}
	}
	return lines
}

// workloadHeader renders the identity lines shared by all workload summaries.
func workloadHeader(kind string, m metav1.ObjectMeta, extra string) []string {
	owner := "none"
	switch {
	case m.Annotations["meta.helm.sh/release-name"] != "":
		owner = "Helm release " + m.Annotations["meta.helm.sh/release-name"]
	case len(m.OwnerReferences) > 0:
		owner = m.OwnerReferences[0].Kind + "/" + m.OwnerReferences[0].Name
	}
	line := fmt.Sprintf("Owner: %s  Created: %s", owner, ts(m.CreationTimestamp.Time))
	if extra != "" {
		line += "  " + extra
	}
	return []string{fmt.Sprintf("%s %s/%s", kind, m.Namespace, m.Name), line, "Labels: " + summarizeLabels(m.Labels)}
}

func selectorText(sel *metav1.LabelSelector) string {
	if sel == nil {
		return "none"
	}
	return metav1.FormatLabelSelector(sel)
}

func templateLines(spec corev1.PodSpec) []string {
	lines := []string{"Pod template:"}
	for _, c := range spec.InitContainers {
		lines = append(lines, containerLines(c, nil)...)
	}
	for _, c := range spec.Containers {
		lines = append(lines, containerLines(c, nil)...)
	}
	return lines
}

func omittedLine(what string) string {
	return fmt.Sprintf("(omitted: %s; %s)", what, omittedHint)
}

// renderDeploymentSummary is the curated describe view of a Deployment.
func renderDeploymentSummary(d *appsv1.Deployment) string {
	replicas := int32(1)
	if d.Spec.Replicas != nil {
		replicas = *d.Spec.Replicas
	}
	revision := ""
	if r := d.Annotations["deployment.kubernetes.io/revision"]; r != "" {
		revision = "Revision: " + r
	}
	lines := workloadHeader("Deployment", d.ObjectMeta, revision)
	lines = append(lines,
		fmt.Sprintf("Replicas: desired=%d updated=%d ready=%d available=%d unavailable=%d", replicas, d.Status.UpdatedReplicas, d.Status.ReadyReplicas, d.Status.AvailableReplicas, d.Status.UnavailableReplicas),
		"Strategy: "+strategyText(d.Spec.Strategy)+fmt.Sprintf("  minReadySeconds=%d  progressDeadline=%ds  paused=%t", d.Spec.MinReadySeconds, deref(d.Spec.ProgressDeadlineSeconds), d.Spec.Paused),
		"Selector: "+selectorText(d.Spec.Selector))
	conds := make([]condition, len(d.Status.Conditions))
	for i, c := range d.Status.Conditions {
		conds[i] = condition{string(c.Type), string(c.Status), c.Reason, c.Message}
	}
	lines = append(lines, conditionLines(conds)...)
	lines = append(lines, templateLines(d.Spec.Template.Spec)...)
	lines = append(lines, omittedLine("pod template env, args, volumes, security context, annotations"))
	return strings.Join(lines, "\n")
}

func deref(p *int32) int32 {
	if p == nil {
		return 0
	}
	return *p
}

func strategyText(s appsv1.DeploymentStrategy) string {
	t := string(s.Type)
	if s.RollingUpdate != nil {
		if s.RollingUpdate.MaxSurge != nil {
			t += " maxSurge=" + s.RollingUpdate.MaxSurge.String()
		}
		if s.RollingUpdate.MaxUnavailable != nil {
			t += " maxUnavailable=" + s.RollingUpdate.MaxUnavailable.String()
		}
	}
	return t
}

// renderStatefulSetSummary is the curated describe view of a StatefulSet.
func renderStatefulSetSummary(s *appsv1.StatefulSet) string {
	replicas := int32(1)
	if s.Spec.Replicas != nil {
		replicas = *s.Spec.Replicas
	}
	lines := workloadHeader("StatefulSet", s.ObjectMeta, "Service: "+s.Spec.ServiceName)
	lines = append(lines,
		fmt.Sprintf("Replicas: desired=%d current=%d updated=%d ready=%d available=%d", replicas, s.Status.CurrentReplicas, s.Status.UpdatedReplicas, s.Status.ReadyReplicas, s.Status.AvailableReplicas),
		fmt.Sprintf("Update: %s  podManagement=%s  revisions: current=%s update=%s", s.Spec.UpdateStrategy.Type, s.Spec.PodManagementPolicy, s.Status.CurrentRevision, s.Status.UpdateRevision),
		"Selector: "+selectorText(s.Spec.Selector))
	for _, p := range s.Spec.VolumeClaimTemplates {
		class := "default"
		if p.Spec.StorageClassName != nil {
			class = *p.Spec.StorageClassName
		}
		lines = append(lines, fmt.Sprintf("Volume claim: %s %s class=%s", p.Name, quantities(p.Spec.Resources.Requests), class))
	}
	conds := make([]condition, len(s.Status.Conditions))
	for i, c := range s.Status.Conditions {
		conds[i] = condition{string(c.Type), string(c.Status), c.Reason, c.Message}
	}
	lines = append(lines, conditionLines(conds)...)
	lines = append(lines, templateLines(s.Spec.Template.Spec)...)
	lines = append(lines, omittedLine("pod template env, args, volumes, security context, annotations"))
	return strings.Join(lines, "\n")
}

// renderDaemonSetSummary is the curated describe view of a DaemonSet.
func renderDaemonSetSummary(d *appsv1.DaemonSet) string {
	st := d.Status
	lines := workloadHeader("DaemonSet", d.ObjectMeta, "")
	lines = append(lines,
		fmt.Sprintf("Pods: desired=%d current=%d updated=%d ready=%d available=%d unavailable=%d misscheduled=%d", st.DesiredNumberScheduled, st.CurrentNumberScheduled, st.UpdatedNumberScheduled, st.NumberReady, st.NumberAvailable, st.NumberUnavailable, st.NumberMisscheduled),
		"Update: "+string(d.Spec.UpdateStrategy.Type),
		"Selector: "+selectorText(d.Spec.Selector))
	if len(d.Spec.Template.Spec.NodeSelector) > 0 {
		lines = append(lines, "Node selector: "+labelsText(d.Spec.Template.Spec.NodeSelector))
	}
	conds := make([]condition, len(st.Conditions))
	for i, c := range st.Conditions {
		conds[i] = condition{string(c.Type), string(c.Status), c.Reason, c.Message}
	}
	lines = append(lines, conditionLines(conds)...)
	lines = append(lines, templateLines(d.Spec.Template.Spec)...)
	lines = append(lines, omittedLine("pod template env, args, volumes, security context, tolerations, annotations"))
	return strings.Join(lines, "\n")
}

func labelsText(m map[string]string) string {
	return metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: m})
}

func timeText(t *metav1.Time) string {
	if t == nil {
		return "-"
	}
	return ts(t.Time)
}

func ptrText[T any](p *T) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprint(*p)
}

// renderJobSummary is the curated describe view of a Job.
func renderJobSummary(j *batchv1.Job) string {
	st := j.Status
	lines := workloadHeader("Job", j.ObjectMeta, "")
	lines = append(lines,
		fmt.Sprintf("Spec: completions=%s parallelism=%s backoffLimit=%s activeDeadline=%ss", ptrText(j.Spec.Completions), ptrText(j.Spec.Parallelism), ptrText(j.Spec.BackoffLimit), ptrText(j.Spec.ActiveDeadlineSeconds)),
		fmt.Sprintf("Status: active=%d succeeded=%d failed=%d ready=%s  started=%s completed=%s", st.Active, st.Succeeded, st.Failed, ptrText(st.Ready), timeText(st.StartTime), timeText(st.CompletionTime)))
	conds := make([]condition, len(st.Conditions))
	for i, c := range st.Conditions {
		conds[i] = condition{string(c.Type), string(c.Status), c.Reason, c.Message}
	}
	lines = append(lines, conditionLines(conds)...)
	lines = append(lines, templateLines(j.Spec.Template.Spec)...)
	lines = append(lines, omittedLine("pod template env, args, volumes, security context, annotations"))
	return strings.Join(lines, "\n")
}

// renderCronJobSummary is the curated describe view of a CronJob.
func renderCronJobSummary(c *batchv1.CronJob) string {
	st := c.Status
	suspend := false
	if c.Spec.Suspend != nil {
		suspend = *c.Spec.Suspend
	}
	lines := workloadHeader("CronJob", c.ObjectMeta, "")
	lines = append(lines,
		fmt.Sprintf("Schedule: %s  timezone=%s  suspend=%t  concurrency=%s  startingDeadline=%ss", c.Spec.Schedule, ptrText(c.Spec.TimeZone), suspend, c.Spec.ConcurrencyPolicy, ptrText(c.Spec.StartingDeadlineSeconds)),
		fmt.Sprintf("History: keepSuccessful=%s keepFailed=%s", ptrText(c.Spec.SuccessfulJobsHistoryLimit), ptrText(c.Spec.FailedJobsHistoryLimit)),
		fmt.Sprintf("Status: active=%d lastSchedule=%s lastSuccessful=%s", len(st.Active), timeText(st.LastScheduleTime), timeText(st.LastSuccessfulTime)))
	lines = append(lines, templateLines(c.Spec.JobTemplate.Spec.Template.Spec)...)
	lines = append(lines, omittedLine("job template env, args, volumes, security context, annotations"))
	return strings.Join(lines, "\n")
}
