package k8s

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// recentRestartWindow is how long after its last termination a restarted
// container still counts as a problem.
const recentRestartWindow = time.Hour

// defaultProblemRows is how many problem pods are shown when limit is 0.
const defaultProblemRows = 50

// problemPod is one row of the problems_only result.
type problemPod struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Ready     string `json:"ready"`  // "ready/total" containers
	Status    string `json:"status"` // pod phase
	Restarts  int32  `json:"restarts"`
	Problem   string `json:"problem"`
}

// problemData is the JSON payload of problems_only.
type problemData struct {
	Scanned int          `json:"scanned"` // pods examined
	Total   int          `json:"total"`   // problem pods before limit
	Pods    []problemPod `json:"pods"`
}

// lastTermination returns the latest finish time and its reason among the
// last terminations of the pod's containers; ok is false when none is known.
func lastTermination(pod *corev1.Pod) (finished time.Time, reason string, ok bool) {
	for _, st := range pod.Status.ContainerStatuses {
		t := st.LastTerminationState.Terminated
		if t == nil || t.FinishedAt.IsZero() || (ok && !t.FinishedAt.After(finished)) {
			continue
		}
		finished, reason, ok = t.FinishedAt.Time, t.Reason, true
	}
	return finished, reason, ok
}

// shortAge renders d as one unit: seconds, minutes, hours or days.
func shortAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// recentRestart returns "restarted <n>x, last <reason> <age> ago" when a
// container of the pod terminated within recentRestartWindow before now, else "".
func recentRestart(pod *corev1.Pod, now time.Time) string {
	restarts := podRestarts(pod)
	finished, reason, ok := lastTermination(pod)
	if restarts == 0 || !ok || now.Sub(finished) > recentRestartWindow {
		return ""
	}
	if reason == "" {
		reason = "terminated"
	}
	return fmt.Sprintf("restarted %dx, last %s %s ago", restarts, reason, shortAge(max(now.Sub(finished), 0)))
}

// podProblem returns a one-line reason the pod needs attention, or "" when it
// is healthy. A pod is a problem when:
//   - phase is Failed: "Failed: <reason>" (status reason, else "Failed");
//   - it is not Ready and not Succeeded: podNotReadyReason(pod);
//   - it is Ready but a container restarted and its last termination
//     finished within recentRestartWindow before now:
//     "restarted <n>x, last <terminated reason> <age> ago".
//
// Succeeded pods, and pods being deleted (DeletionTimestamp set), are
// healthy. now is the reference time for restart recency.
func podProblem(pod *corev1.Pod, now time.Time) string {
	switch {
	case pod.DeletionTimestamp != nil, pod.Status.Phase == corev1.PodSucceeded:
		return ""
	case pod.Status.Phase == corev1.PodFailed:
		if pod.Status.Reason != "" {
			return "Failed: " + pod.Status.Reason
		}
		return "Failed"
	case !podReady(pod):
		return podNotReadyReason(pod)
	}
	return recentRestart(pod, now)
}

// readyCount renders the "ready/total" containers of pod.
func readyCount(pod *corev1.Pod) string {
	ready := 0
	for _, st := range pod.Status.ContainerStatuses {
		if st.Ready {
			ready++
		}
	}
	return fmt.Sprintf("%d/%d", ready, len(pod.Spec.Containers))
}

// problemPods filters pods to those with a problem, ordered by restarts
// descending, then namespace and name, and keeps at most limit of them
// (0 means defaultProblemRows, -1 keeps all). It returns the shown rows and
// the number of problem pods before limiting.
func problemPods(pods []corev1.Pod, now time.Time, limit int) ([]problemPod, int) {
	var rows []problemPod
	for i := range pods {
		if problem := podProblem(&pods[i], now); problem != "" {
			rows = append(rows, problemPod{
				Namespace: pods[i].Namespace, Name: pods[i].Name, Ready: readyCount(&pods[i]),
				Status: string(pods[i].Status.Phase), Restarts: podRestarts(&pods[i]), Problem: problem,
			})
		}
	}
	slices.SortFunc(rows, func(a, b problemPod) int {
		return cmp.Or(cmp.Compare(b.Restarts, a.Restarts), strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Name, b.Name))
	})
	total := len(rows)
	if limit == 0 {
		limit = defaultProblemRows
	}
	if limit > 0 && total > limit {
		rows = rows[:limit]
	}
	return rows, total
}

// renderProblemPods renders rows as a tab-separated table with columns
// [NAMESPACE] NAME READY STATUS RESTARTS PROBLEM (NAMESPACE only when
// withNamespace). A footer "[showing N of M problem pods; raise limit]" is
// added when rows were cut. With no problems it returns
// "no problem pods among <scanned> scanned".
func renderProblemPods(rows []problemPod, scanned, total int, withNamespace bool) string {
	if total == 0 {
		return fmt.Sprintf("no problem pods among %d scanned", scanned)
	}
	header := []string{"NAME", "READY", "STATUS", "RESTARTS", "PROBLEM"}
	if withNamespace {
		header = append([]string{"NAMESPACE"}, header...)
	}
	table := [][]string{header}
	for _, r := range rows {
		cells := []string{r.Name, r.Ready, r.Status, fmt.Sprint(r.Restarts), r.Problem}
		if withNamespace {
			cells = append([]string{r.Namespace}, cells...)
		}
		table = append(table, cells)
	}
	text := tsvRows(table)
	if len(rows) < total {
		text += fmt.Sprintf("\n[showing %d of %d problem pods; raise limit]", len(rows), total)
	}
	return text
}

// fetchProblems lists pods like the plain table path (no API limit) and
// returns the problem rendering and its JSON payload.
func (ks *k8sServer) fetchProblems(ctx context.Context, kind string, req GetRequest, limit int, now time.Time) (string, any, error) {
	req.Limit = 0
	pods, err := listTyped[corev1.Pod](ctx, ks.cluster, kind, req)
	if err != nil {
		return "", nil, err
	}
	rows, total := problemPods(pods, now, limit)
	data := problemData{Scanned: len(pods), Total: total, Pods: rows}
	if data.Pods == nil {
		data.Pods = []problemPod{}
	}
	return renderProblemPods(rows, len(pods), total, req.AllNamespaces), data, nil
}
