package k8s

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type problemsTestSuite struct {
	suite.Suite
	now time.Time
}

func TestProblemsTestSuite(t *testing.T) {
	suite.Run(t, &problemsTestSuite{now: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)})
}

// readyPod is a Running, Ready pod on a node with one container.
func readyPod(ns, name string) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}},
		},
	}
}

// waitingPod is a Running pod that is not ready because of a waiting reason.
func waitingPod(ns, name, reason string, restarts int32) corev1.Pod {
	p := readyPod(ns, name)
	p.Status.Conditions[0].Status = corev1.ConditionFalse
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: "app", RestartCount: restarts,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}},
	}}
	return p
}

// restartedPod is a Ready pod whose container last terminated ago before now.
func (s *problemsTestSuite) restartedPod(name string, ago time.Duration) corev1.Pod {
	p := readyPod("ns", name)
	p.Status.ContainerStatuses[0].RestartCount = 2
	p.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{
		Reason: "Error", FinishedAt: metav1.NewTime(s.now.Add(-ago)),
	}
	return p
}

func (s *problemsTestSuite) TestPodProblemTable() {
	unschedulable := readyPod("ns", "u")
	unschedulable.Spec.NodeName = ""
	unschedulable.Status.Phase = corev1.PodPending
	unschedulable.Status.Conditions = []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes available",
	}}
	failed := readyPod("ns", "f")
	failed.Status.Phase, failed.Status.Reason = corev1.PodFailed, "Evicted"
	failedBare := readyPod("ns", "fb")
	failedBare.Status.Phase = corev1.PodFailed
	succeeded := waitingPod("ns", "s", "x", 0)
	succeeded.Status.Phase = corev1.PodSucceeded
	deleting := waitingPod("ns", "d", "CrashLoopBackOff", 0)
	deleting.DeletionTimestamp = &metav1.Time{Time: s.now}
	cases := []struct {
		name string
		pod  corev1.Pod
		want string
	}{
		{"healthy", readyPod("ns", "h"), ""},
		{"crashloop", waitingPod("ns", "c", "CrashLoopBackOff", 5), "CrashLoopBackOff"},
		{"image pull", waitingPod("ns", "i", "ImagePullBackOff", 0), "ImagePullBackOff"},
		{"unschedulable", unschedulable, "not scheduled: Unschedulable: 0/3 nodes available"},
		{"failed with reason", failed, "Failed: Evicted"},
		{"failed bare", failedBare, "Failed"},
		{"succeeded", succeeded, ""},
		{"deleting", deleting, ""},
		{"restarted 10m ago", s.restartedPod("r", 10*time.Minute), "restarted 2x, last Error 10m ago"},
		{"restarted 3 days ago", s.restartedPod("r", 72*time.Hour), ""},
		{"window boundary", s.restartedPod("r", recentRestartWindow), "restarted 2x, last Error 1h ago"},
		{"one second past window", s.restartedPod("r", recentRestartWindow+time.Second), ""},
	}
	for _, tc := range cases {
		s.Equal(tc.want, podProblem(&tc.pod, s.now), tc.name)
	}
}

func (s *problemsTestSuite) TestRestartWithoutTerminationTimeOrReason() {
	noTime := readyPod("ns", "a")
	noTime.Status.ContainerStatuses[0].RestartCount = 1
	s.Empty(podProblem(&noTime, s.now))
	noReason := s.restartedPod("b", 30*time.Second)
	noReason.Status.ContainerStatuses[0].LastTerminationState.Terminated.Reason = ""
	s.Equal("restarted 2x, last terminated 30s ago", podProblem(&noReason, s.now))
	future := s.restartedPod("c", -time.Minute)
	s.Equal("restarted 2x, last Error 0s ago", podProblem(&future, s.now))
}

func (s *problemsTestSuite) TestLastTerminationPicksLatest() {
	p := s.restartedPod("p", time.Hour)
	p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, corev1.ContainerStatus{Name: "side"}, corev1.ContainerStatus{
		Name: "late",
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			Reason: "OOMKilled", FinishedAt: metav1.NewTime(s.now.Add(-time.Minute)),
		}},
	})
	finished, reason, ok := lastTermination(&p)
	s.True(ok)
	s.Equal("OOMKilled", reason)
	s.Equal(s.now.Add(-time.Minute), finished)
	_, _, ok = lastTermination(&corev1.Pod{})
	s.False(ok)
}

func (s *problemsTestSuite) TestShortAge() {
	for d, want := range map[time.Duration]string{
		5 * time.Second: "5s", 10 * time.Minute: "10m", 90 * time.Minute: "1h", 49 * time.Hour: "2d",
	} {
		s.Equal(want, shortAge(d))
	}
}

func (s *problemsTestSuite) problemSet() []corev1.Pod {
	two := waitingPod("b", "two", "CrashLoopBackOff", 9)
	one := waitingPod("a", "one", "ImagePullBackOff", 0)
	three := waitingPod("a", "three", "ImagePullBackOff", 3)
	four := waitingPod("c", "four", "ImagePullBackOff", 0)
	return []corev1.Pod{readyPod("a", "ok"), four, three, one, two, readyPod("c", "ok2")}
}

func (s *problemsTestSuite) TestProblemPodsOrderingAndLimit() {
	pods := s.problemSet()
	rows, total := problemPods(pods, s.now, 0)
	s.Equal(4, total)
	s.Equal([]string{"b/two", "a/three", "a/one", "c/four"}, rowNames(rows))
	s.Equal("0/1", rows[0].Ready)
	s.Equal(int32(9), rows[0].Restarts)
	rows, total = problemPods(pods, s.now, 2)
	s.Equal(4, total)
	s.Equal([]string{"b/two", "a/three"}, rowNames(rows))
	rows, _ = problemPods(pods, s.now, -1)
	s.Len(rows, 4)

	many := make([]corev1.Pod, defaultProblemRows+5)
	for i := range many {
		many[i] = waitingPod("ns", string(rune('a'+i%26))+string(rune('a'+i/26)), "ImagePullBackOff", 0)
	}
	rows, total = problemPods(many, s.now, 0)
	s.Len(rows, defaultProblemRows)
	s.Equal(len(many), total)
}

func (s *problemsTestSuite) TestProblemPodsReadyCountPartial() {
	p := waitingPod("ns", "half", "CrashLoopBackOff", 1)
	p.Spec.Containers = []corev1.Container{{Name: "app"}, {Name: "side"}}
	p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, corev1.ContainerStatus{Name: "side", Ready: true})
	s.Equal("1/2", readyCount(&p))
	rows, _ := problemPods([]corev1.Pod{p}, s.now, 0)
	s.Require().Len(rows, 1)
	s.Equal("1/2", rows[0].Ready)
}

func rowNames(rows []problemPod) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Namespace + "/" + r.Name
	}
	return out
}

func (s *problemsTestSuite) TestRenderProblemPods() {
	rows, total := problemPods(s.problemSet(), s.now, 2)
	s.Equal("NAMESPACE\tNAME\tREADY\tSTATUS\tRESTARTS\tPROBLEM\n"+
		"b\ttwo\t0/1\tRunning\t9\tCrashLoopBackOff\n"+
		"a\tthree\t0/1\tRunning\t3\tImagePullBackOff\n"+
		"[showing 2 of 4 problem pods; raise limit]", renderProblemPods(rows, 6, total, true))
	s.Equal("NAME\tREADY\tSTATUS\tRESTARTS\tPROBLEM\n"+
		"two\t0/1\tRunning\t9\tCrashLoopBackOff", renderProblemPods(rows[:1], 6, 1, false))
	s.Equal("no problem pods among 12 scanned", renderProblemPods(nil, 12, 0, true))
}

func (s *problemsTestSuite) podList(pods ...map[string]any) stubResponse {
	return listBody(s.T(), "PodList", pods...)
}

// problemPodDoc is a pod document: Pending and unschedulable when reason is set, else Running and Ready.
func problemPodDoc(ns, name, reason string) map[string]any {
	status := map[string]any{"phase": "Running", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	spec := map[string]any{"nodeName": "n1", "containers": []any{map[string]any{"name": "app"}}}
	if reason != "" {
		delete(spec, "nodeName")
		status = map[string]any{"phase": "Pending", "conditions": []any{map[string]any{
			"type": "PodScheduled", "status": "False", "reason": reason, "message": "no nodes",
		}}}
	}
	return map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"namespace": ns, "name": name}, "spec": spec, "status": status}
}

func (s *problemsTestSuite) TestHandlerAllNamespacesReadsOnce() {
	cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/pods": s.podList(problemPodDoc("a", "ok", ""), problemPodDoc("b", "stuck", "Unschedulable")),
	})
	args := map[string]any{"kind": "pods", "all_namespaces": true, "problems_only": true, "label_selector": "app=web", "field_selector": "status.phase!=Succeeded"}
	res := callTool(s.T(), cs, ToolGetResources, args)
	text := resultText(res)
	s.False(res.IsError, text)
	s.Contains(text, "NAMESPACE\tNAME\tREADY\tSTATUS\tRESTARTS\tPROBLEM\nb\tstuck\t0/1\tPending\t0\tnot scheduled: Unschedulable: no nodes")
	s.NotContains(text, "ok\t")
	reqs := api.requestsTo("/api/v1/pods")
	s.Require().Len(reqs, 1)
	q := api.queryOf(s.T(), "/api/v1/pods")
	s.Equal("app=web", q.Get("labelSelector"))
	s.Equal("status.phase!=Succeeded", q.Get("fieldSelector"))
	s.Empty(q.Get("limit"))

	args["format"] = formatJSON
	text = resultText(callTool(s.T(), cs, ToolGetResources, args))
	var env struct {
		Data problemData `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(text), &env), text)
	s.Equal(2, env.Data.Scanned)
	s.Equal(1, env.Data.Total)
	s.Require().Len(env.Data.Pods, 1)
	s.Equal("stuck", env.Data.Pods[0].Name)
}

func (s *problemsTestSuite) TestHandlerNamespaceAndEmpty() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods": s.podList(problemPodDoc("default", "ok", "")),
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "problems_only": true, "limit": -1})
	s.False(res.IsError, resultText(res))
	s.Contains(resultText(res), "no problem pods among 1 scanned")
	res = callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "problems_only": true, "format": formatJSON})
	s.Contains(resultText(res), `"pods": []`)
}

func (s *problemsTestSuite) TestHandlerRejections() {
	cs, api := serveTools(s.T(), Options{AllowedNamespaces: []string{"a"}}, nil)
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"kind", map[string]any{"kind": "deployments", "problems_only": true}, "requires kind pods"},
		{"name", map[string]any{"kind": "pods", "name": "x", "problems_only": true}, `"name"`},
		{"continue", map[string]any{"kind": "pods", "continue": "t", "problems_only": true}, `"continue"`},
		{"output", map[string]any{"kind": "pods", "output": "full", "problems_only": true}, `"output"`},
		{"limit", map[string]any{"kind": "pods", "limit": -2, "problems_only": true}, `"limit"`},
		{"allowlist", map[string]any{"kind": "pods", "all_namespaces": true, "problems_only": true}, "all_namespaces"},
		{"other namespace", map[string]any{"kind": "pods", "namespace": "b", "problems_only": true}, `"b"`},
	}
	for _, tc := range cases {
		res := callTool(s.T(), cs, ToolGetResources, tc.args)
		s.True(res.IsError, tc.name)
		s.Contains(resultText(res), tc.want, tc.name)
	}
	s.Empty(api.requestsTo("/api/v1/pods"))
	s.Empty(api.requestsTo("/api/v1/namespaces/a/pods"))
}

func (s *problemsTestSuite) TestHandlerListError() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/pods": {Status: 500, Body: statusBody(500, "InternalError", "boom")},
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "all_namespaces": true, "problems_only": true})
	s.True(res.IsError)
	s.Contains(resultText(res), "boom")
}

func (s *problemsTestSuite) TestToolSchemaAdvertisesProblemsOnly() {
	cs, _ := serveTools(s.T(), Options{}, nil)
	list, err := cs.ListTools(context.Background(), nil)
	s.Require().NoError(err)
	for _, tl := range list.Tools {
		if tl.Name != ToolGetResources {
			continue
		}
		raw, err := json.Marshal(tl.InputSchema)
		s.Require().NoError(err)
		var schema struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		}
		s.Require().NoError(json.Unmarshal(raw, &schema))
		s.Equal("boolean", schema.Properties["problems_only"].Type)
		return
	}
	s.Fail("k8s_get_resources not listed")
}
