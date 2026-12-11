package k8s

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

type compactTestSuite struct {
	suite.Suite
}

func TestCompactTestSuite(t *testing.T) {
	suite.Run(t, new(compactTestSuite))
}

func (s *compactTestSuite) TestTSVSanitizesCells() {
	s.Equal("a b\tc d\ne\tf", tsvRows([][]string{{"a\tb", "c\nd"}, {"e", "f"}}))
	s.Equal("plain", tsvCell("plain"))
	s.Equal("ab", tsvCell("a\r\nb")[:1]+"b")
}

func (s *compactTestSuite) TestCommonDomainSuffix() {
	s.Equal(".us-west-2.compute.internal", commonDomainSuffix([]string{"ip-1.us-west-2.compute.internal", "ip-2.us-west-2.compute.internal"}))
	s.Equal(".internal", commonDomainSuffix([]string{"a.b.internal", "c.d.internal"}))
	s.Empty(commonDomainSuffix([]string{"only.one.internal"}), "a single row has nothing to compare")
	s.Empty(commonDomainSuffix([]string{"a", "b"}))
	s.Empty(commonDomainSuffix([]string{"a.x", "b.y"}))
}

func (s *compactTestSuite) podTable() *Table {
	return &Table{
		Columns: []TableColumn{{Name: "Name"}, {Name: "Ready"}, {Name: "Node", Priority: 1}, {Name: "Nominated Node", Priority: 1}, {Name: "Gates"}},
		Rows: []TableRow{
			{Cells: []any{"a", "1/1", "ip-1.dom.internal", "<none>", "<none>"}},
			{Cells: []any{"b", "0/1", "ip-2.dom.internal", "<none>", "<none>"}},
		},
	}
}

func (s *compactTestSuite) TestCompactTableSummaryHidesPriorityAndNoneColumns() {
	rows, notes := compactTable(s.podTable(), false)
	s.Equal([][]string{{"NAME", "READY"}, {"a", "1/1"}, {"b", "0/1"}}, rows)
	s.Empty(notes)
}

func (s *compactTestSuite) TestCompactTableWideKeepsPriorityDropsNoneAndStripsNodeSuffix() {
	rows, notes := compactTable(s.podTable(), true)
	s.Equal([][]string{{"NAME", "READY", "NODE"}, {"a", "1/1", "ip-1"}, {"b", "0/1", "ip-2"}}, rows)
	s.Equal([]string{`NODE: suffix ".dom.internal" stripped`}, notes)
	s.Contains(renderTable(s.podTable(), true), "\n(NODE: suffix")
}

func (s *compactTestSuite) TestCompactTableShortRowAndEmptyTable() {
	t := &Table{Columns: []TableColumn{{Name: "A"}, {Name: "B"}}, Rows: []TableRow{{Cells: []any{"x"}}}}
	rows, _ := compactTable(t, false)
	s.Equal([][]string{{"A", "B"}, {"x", ""}}, rows)
	rows, _ = compactTable(&Table{Columns: []TableColumn{{Name: "A"}}}, false)
	s.Equal([][]string{{"A"}}, rows, "no rows keeps the header")
}

func (s *compactTestSuite) TestCleanForSummary() {
	obj := map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{
			"name": "p", "uid": "u", "resourceVersion": "1", "generation": int64(1), "labels": map[string]any{"a": "b"},
			"annotations":     map[string]any{"keep": "1", "scaleops.sh/x": "y", "karpenter.sh/z": "y"},
			"ownerReferences": []any{map[string]any{"kind": "ReplicaSet", "name": "rs", "uid": "u2", "controller": true, "blockOwnerDeletion": true}},
		},
		"spec": map[string]any{
			"dnsPolicy": "ClusterFirst", "schedulerName": "default-scheduler", "priority": int64(0), "nodeName": "n",
			"terminationGracePeriodSeconds": int64(30), "restartPolicy": "Always", "enableServiceLinks": true,
			"securityContext": map[string]any{},
			"volumes":         []any{map[string]any{"name": "kube-api-access-x"}, map[string]any{"name": "data"}},
			"tolerations": []any{
				map[string]any{"key": "node.kubernetes.io/not-ready", "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": int64(300)},
				map[string]any{"key": "dedicated", "operator": "Equal", "value": "x", "effect": "NoSchedule"},
			},
			"containers": []any{map[string]any{
				"name": "c", "image": "i", "terminationMessagePath": "/dev/termination-log", "nothing": nil, "empty": "",
				"livenessProbe": map[string]any{"scheme": "HTTP", "successThreshold": int64(1), "periodSeconds": int64(10)},
				"volumeMounts":  []any{map[string]any{"name": "kube-api-access-x"}, map[string]any{"name": "data", "mountPath": "/d"}},
				"ports":         []any{map[string]any{"containerPort": int64(80), "protocol": "TCP"}},
			}},
		},
		"status": map[string]any{"images": []any{"x"}, "hostIPs": []any{"1"}, "phase": "Running"},
	}
	got := cleanForSummary(obj)
	b, _ := json.Marshal(got)
	out := string(b)
	for _, gone := range []string{"uid", "resourceVersion", "generation", "scaleops", "karpenter", "dnsPolicy", "schedulerName", "kube-api-access",
		"not-ready", "terminationMessagePath", "securityContext", "images", "hostIPs", "controller", "nothing", "TCP", "HTTP", "restartPolicy", "enableServiceLinks"} {
		s.NotContains(out, gone)
	}
	for _, kept := range []string{`"keep":"1"`, `"nodeName":"n"`, "dedicated", `"data"`, `"/d"`, `"periodSeconds":10`, `"phase":"Running"`, `"rs"`, `"containerPort":80`} {
		s.Contains(out, kept)
	}
	s.Equal(map[string]any{}, cleanForSummary(nil), "nil input yields an empty map")
	s.Equal("x", cleanValue("k", "x"), "scalars pass through")
	s.Equal(map[string]any{"a": "b"}, filterAnnotations(map[string]any{"a": "b"}))
	s.Equal("odd", filterAnnotations("odd"), "non-map annotations are left alone")
	s.False(isNoiseListItem("volumes", "not a map"))
	s.False(isNoiseListItem("other", map[string]any{"name": "kube-api-access-x"}))
}

func (s *compactTestSuite) TestToYAMLFallsBackOnEncodingError() {
	s.Equal("a: 1", toYAML(map[string]any{"a": 1}))
	s.Contains(toYAML(map[string]any{"c": make(chan int)}), "map[")
}

func (s *compactTestSuite) pod() *corev1.Pod {
	started := metav1.NewTime(time.Date(2026, 12, 8, 18, 4, 17, 0, time.UTC))
	died := metav1.NewTime(time.Date(2026, 12, 8, 18, 4, 14, 0, time.UTC))
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns", Name: "web-1", CreationTimestamp: started,
			Labels:          map[string]string{"app.kubernetes.io/name": "web", "pod-template-hash": "abc", "x": "y"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc"}},
		},
		Spec: corev1.PodSpec{
			NodeName:       "node-1",
			InitContainers: []corev1.Container{{Name: "init", Image: "busybox"}},
			Containers: []corev1.Container{{
				Name: "app", Image: "reg/app:v1",
				Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 8080, Protocol: corev1.ProtocolTCP}},
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
					Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
				},
				LivenessProbe:  &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/health", Port: intstr.FromString("http")}}, PeriodSeconds: 10, TimeoutSeconds: 1, FailureThreshold: 3},
				ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(8080)}}},
				StartupProbe:   &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"cat", "/ok"}}}},
			}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning, PodIP: "10.0.0.1", QOSClass: corev1.PodQOSBurstable,
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionFalse, Reason: "ContainersNotReady", Message: "containers with unready status: [app]"},
				{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
			},
			InitContainerStatuses: []corev1.ContainerStatus{{Name: "init", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed", FinishedAt: died}}}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "app", RestartCount: 3,
				State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off 5m"}},
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137, FinishedAt: died}},
			}},
		},
	}
}

func (s *compactTestSuite) TestRenderPodSummary() {
	out := renderPodSummary(s.pod())
	for _, want := range []string{
		"Pod ns/web-1",
		"Owner: ReplicaSet/web-abc  Node: node-1  IP: 10.0.0.1  QoS: Burstable",
		"Phase: Running  Conditions: Ready=False PodScheduled=True",
		"not Ready: ContainersNotReady containers with unready status: [app]",
		"Labels: app.kubernetes.io/name=web (+2 more labels)",
		"Init containers:",
		"init  image=busybox  ready=false restarts=0  terminated Completed exit=0",
		"Containers:",
		"app  image=reg/app:v1  ready=false restarts=3  waiting CrashLoopBackOff (back-off 5m)",
		"last terminated: OOMKilled exit=137 at 2026-12-08T18:04:14Z  -> k8s_get_logs previous=true",
		"requests: cpu=100m memory=128Mi  limits: memory=1Gi",
		"liveness: GET :http/health every 10s timeout 1s fail>=3",
		"readiness: tcp :8080",
		"startup: exec cat /ok",
		"ports: http:8080/TCP",
		"use output=full for everything",
	} {
		s.Contains(out, want)
	}
}

func (s *compactTestSuite) TestRenderPodSummaryMinimalAndStatusMessage() {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "p"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "i", LivenessProbe: &corev1.Probe{}, ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{GRPC: &corev1.GRPCAction{Port: 9}}}}}},
		Status:     corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "node pressure"},
	}
	out := renderPodSummary(p)
	s.Contains(out, "Owner: none")
	s.Contains(out, "Status: Evicted node pressure")
	s.Contains(out, "Labels: none")
	s.Contains(out, "liveness: custom")
	s.Contains(out, "readiness: grpc :9")
	s.Contains(out, "requests: none  limits: none")
	s.NotContains(out, "last terminated")
	s.NotContains(out, "ready=")
	out = renderPodSummary(&corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
		{Name: "c", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(time.Unix(0, 0))}}}}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "i"}}}})
	s.Contains(out, "running since 1970-01-01T00:00:00Z")
	s.Equal("unknown", containerStateText(corev1.ContainerStatus{}))
	s.Contains(renderPodSummary(&corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "c", LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error"}}}}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c"}}}}), "last terminated: Error exit=0 at 0001-01-01T00:00:00Z\n")
}

func (s *compactTestSuite) TestRenderNodeSummary() {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "node-1", CreationTimestamp: metav1.NewTime(time.Date(2026, 12, 8, 2, 3, 13, 0, time.UTC)),
			Labels: map[string]string{
				"node.kubernetes.io/instance-type": "c6a.xlarge", "topology.kubernetes.io/zone": "us-west-2b",
				"karpenter.sh/nodepool": "batch", "karpenter.sh/capacity-type": "on-demand",
			},
			Annotations:     map[string]string{"a": "b"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "NodeClaim", Name: "claim-1"}},
		},
		Spec: corev1.NodeSpec{Taints: []corev1.Taint{{Key: "dedicated", Value: "gpu", Effect: corev1.TaintEffectNoSchedule}}, Unschedulable: true},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("3920m")},
			NodeInfo:    corev1.NodeSystemInfo{OSImage: "Bottlerocket", KubeletVersion: "v1.35.9", ContainerRuntimeVersion: "containerd://2.3.7"},
			Images:      []corev1.ContainerImage{{}, {}},
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionFalse, Reason: "KubeletNotReady", Message: "runtime down"},
				{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionTrue, Reason: "Low", Message: "memory"},
				{Type: corev1.NodeDiskPressure, Status: corev1.ConditionFalse},
			},
		},
	}
	out := renderNodeSummary(n)
	for _, want := range []string{
		"Node node-1", "Type: c6a.xlarge  Zone: us-west-2b  OS: Bottlerocket  Kubelet: v1.35.9  Runtime: containerd://2.3.7",
		"Owner: NodeClaim/claim-1  Created: 2026-12-08T02:03:13Z  Unschedulable: true",
		"Capacity: cpu=4 memory=8Gi", "Allocatable: cpu=3920m", "Conditions: Ready=False MemoryPressure=True DiskPressure=False",
		"abnormal Ready: KubeletNotReady runtime down", "abnormal MemoryPressure: Low memory", "Taints: dedicated=gpu:NoSchedule",
		"Pool: karpenter.sh/nodepool=batch karpenter.sh/capacity-type=on-demand", "omitted: 2 cached images, 4 labels, 1 annotations",
	} {
		s.Contains(out, want)
	}
	s.NotContains(out, "abnormal DiskPressure")
	bare := renderNodeSummary(&corev1.Node{})
	s.Contains(bare, "Taints: none")
	s.NotContains(bare, "Pool:")
	s.False(nodeConditionAbnormal(corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionTrue}))
	s.False(nodeConditionAbnormal(corev1.NodeCondition{Type: corev1.NodeNetworkUnavailable, Status: corev1.ConditionFalse}))
}

func (s *compactTestSuite) TestHumanQuantity() {
	s.Equal("512Mi", humanQuantity("memory", resource.MustParse("512Mi")))
	s.Equal("2Gi", humanQuantity("memory", resource.MustParse("2Gi")))
	s.Equal("31.6Mi", humanQuantity("ephemeral-storage", resource.MustParse("33101249")))
	s.Equal("1500Mi", humanQuantity("memory", resource.MustParse("1500Mi")))
	s.Equal("900", humanQuantity("memory", resource.MustParse("900")), "below 1Mi stays as is")
	s.Equal("11m", humanQuantity("cpu", resource.MustParse("11m")))
}

func (s *compactTestSuite) TestSummarizeObjectDispatch() {
	podJSON, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "p", "namespace": "n"}})
	var pod map[string]any
	s.Require().NoError(json.Unmarshal(podJSON, &pod))
	s.Contains(summarizeObject(pod), "Pod n/p")
	s.Contains(summarizeObject(map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": "nn"}}), "Node nn")
	other := summarizeObject(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "d", "uid": "u"}})
	s.Contains(other, "kind: ConfigMap")
	s.NotContains(other, "uid")
	s.Contains(other, "# summary view:")
	// A Pod whose fields cannot be converted falls back to cleaned YAML.
	bad := summarizeObject(map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": "oops"})
	s.Contains(bad, "# summary view:")
	bad = summarizeObject(map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": "oops"})
	s.Contains(bad, "# summary view:")
}

func (s *compactTestSuite) event(reason, typ, msg, obj string, count int32, first, last string) corev1.Event {
	parse := func(v string) metav1.Time {
		t, err := time.Parse(time.RFC3339, v)
		s.Require().NoError(err)
		return metav1.NewTime(t)
	}
	return corev1.Event{
		Type: typ, Reason: reason, Message: msg, Count: count,
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: obj},
		FirstTimestamp: parse(first), LastTimestamp: parse(last),
	}
}

func (s *compactTestSuite) TestGroupEvents() {
	events := []corev1.Event{
		s.event("Unhealthy", "Warning", "probe 503", "a", 2, "2026-01-01T10:00:00Z", "2026-01-01T10:02:00Z"),
		s.event("Unhealthy", "Warning", "probe 503", "b", 2, "2026-01-01T09:00:00Z", "2026-01-01T10:03:00Z"),
		s.event("Unhealthy", "Warning", "probe 503", "a", 0, "2026-01-01T10:01:00Z", "2026-01-01T10:01:00Z"),
		s.event("Unhealthy", "Warning", "probe 503", "c", 1, "2026-01-01T10:00:00Z", "2026-01-01T10:00:00Z"),
		s.event("Failed", "Warning", "cert", "x", 7779, "2026-01-01T08:00:00Z", "2026-01-01T10:04:00Z"),
		s.event("Pulled", "Normal", "image", "a", 1, "2026-01-01T10:00:00Z", "2026-01-01T10:00:00Z"),
	}
	groups := groupEvents(events)
	s.Require().Len(groups, 3)
	s.Equal("Failed", groups[0].Reason, "most frequent first")
	s.Equal(int32(7779), groups[0].Count)
	probe := groups[1]
	s.Equal(int32(2+2+1+1), probe.Count, "a zero count counts as one")
	s.Equal("2026-01-01T09:00:00Z", probe.First)
	s.Equal("2026-01-01T10:03:00Z", probe.Last)
	s.Equal([]string{"Pod/a", "Pod/b", "Pod/c"}, probe.Objects)
	out := renderEventGroups(groups)
	s.Contains(out, "COUNT\tFIRST\tLAST\tTYPE\tREASON\tOBJECTS\tMESSAGE")
	s.Contains(out, "6\t2026-01-01T09:00:00Z\t2026-01-01T10:03:00Z\tWarning\tUnhealthy\tPod/a, Pod/b +1 more\tprobe 503")
	s.Equal("no events found", renderEventGroups(nil))

	// Equal counts order by most recent last-seen.
	tie := groupEvents([]corev1.Event{
		s.event("Old", "Normal", "m", "a", 1, "2026-01-01T01:00:00Z", "2026-01-01T01:00:00Z"),
		s.event("New", "Normal", "m", "a", 1, "2026-01-01T02:00:00Z", "2026-01-01T02:00:00Z"),
	})
	s.Equal("New", tie[0].Reason)
}

func (s *compactTestSuite) TestEventFirstTimeFallback() {
	at := func(h int) time.Time { return time.Date(2026, 1, 1, h, 0, 0, 0, time.UTC) }
	var e corev1.Event
	e.CreationTimestamp = metav1.NewTime(at(1))
	s.Equal(at(1), eventFirstTime(&e))
	e.LastTimestamp = metav1.NewTime(at(4))
	s.Equal(at(4), eventFirstTime(&e))
	e.EventTime = metav1.NewMicroTime(at(3))
	s.Equal(at(3), eventFirstTime(&e))
	e.FirstTimestamp = metav1.NewTime(at(2))
	s.Equal(at(2), eventFirstTime(&e))
}

func (s *compactTestSuite) TestNewestEvents() {
	events := make([]corev1.Event, 5)
	for i := range events {
		events[i].Reason = fmt.Sprint(i)
	}
	kept, omitted := newestEvents(events, 2)
	s.Equal(3, omitted)
	s.Equal("3", kept[0].Reason)
	kept, omitted = newestEvents(events, 0)
	s.Len(kept, 5)
	s.Zero(omitted)
	kept, omitted = newestEvents(events, 9)
	s.Len(kept, 5)
	s.Zero(omitted)
}

// ---- handler level ----------------------------------------------------------

func (s *compactTestSuite) manyEvents(n int) []map[string]any {
	docs := make([]map[string]any, n)
	for i := range docs {
		docs[i] = eventDoc(fmt.Sprintf("R%02d", i), "Warning", fmt.Sprintf("m%02d", i), "web-1", fmt.Sprintf("2026-01-01T10:%02d:00Z", i), "")
	}
	return docs
}

func (s *compactTestSuite) TestEventsDefaultGroupsAndLimits() {
	docs := append(s.manyEvents(3), eventDoc("R00", "Warning", "m00", "web-2", "2026-01-01T11:00:00Z", ""))
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{eventsPath: eventListBody(s.T(), docs...)})
	text := resultText(callTool(s.T(), cs, ToolGetEvents, nil))
	s.Contains(text, "COUNT\tFIRST\tLAST")
	s.Contains(text, "Pod/web-1, Pod/web-2", "identical events collapse into one group")

	text = resultText(callTool(s.T(), cs, ToolGetEvents, map[string]any{"limit": 1}))
	s.Contains(text, "[2 less frequent groups omitted; raise limit]")

	res := callTool(s.T(), cs, ToolGetEvents, map[string]any{"format": "json"})
	var env struct {
		Data []eventGroup `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &env))
	s.Len(env.Data, 3)
}

func (s *compactTestSuite) TestEventsPlainTimelineAppliesLimit() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{eventsPath: eventListBody(s.T(), s.manyEvents(5)...)})
	text := resultText(callTool(s.T(), cs, ToolGetEvents, map[string]any{"group_by": "none", "limit": 2}))
	s.Contains(text, "[3 older events omitted; raise limit]")
	s.Contains(text, "R04")
	s.NotContains(text, "R00")
	s.Contains(text, "LAST SEEN\tTYPE")

	// With an object the timeline is the default.
	cs, _ = serveTools(s.T(), Options{}, map[string]stubResponse{eventsPath: eventListBody(s.T(), s.manyEvents(2)...)})
	text = resultText(callTool(s.T(), cs, ToolGetEvents, map[string]any{"object_kind": "pods", "object_name": "web-1"}))
	s.Contains(text, "LAST SEEN\tTYPE")
	s.NotContains(text, "COUNT\tFIRST")
}

func (s *compactTestSuite) TestEventsArgumentValidation() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{eventsPath: eventListBody(s.T())})
	res := callTool(s.T(), cs, ToolGetEvents, map[string]any{"limit": -1})
	s.True(res.IsError)
	s.Contains(resultText(res), `"limit"`)
	res = callTool(s.T(), cs, ToolGetEvents, map[string]any{"group_by": "reason"})
	s.True(res.IsError)
	s.Contains(resultText(res), `"reason"`)
}

func (s *compactTestSuite) TestDescribeSummaryVersusFull() {
	pod := objDoc("Pod", "web-1", "p1", "")
	pod["spec"] = map[string]any{"dnsPolicy": "ClusterFirst", "nodeName": "n1", "containers": []any{map[string]any{"name": "app", "image": "img"}}}
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		podPath:                             {Body: jsonBody(s.T(), pod)},
		"/api/v1/namespaces/default/events": eventListBody(s.T()),
	})
	summary := resultText(callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "pods", "name": "web-1"}))
	s.Contains(summary, "Pod default/web-1")
	s.Contains(summary, "Node: n1")
	s.Contains(summary, "use output=full for everything")
	s.NotContains(summary, "dnsPolicy")

	full := resultText(callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "pods", "name": "web-1", "output": "full"}))
	s.Contains(full, "dnsPolicy: ClusterFirst")
	s.Contains(full, "uid: p1")
	s.NotContains(full, "Pod default/web-1")

	res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "pods", "name": "web-1", "output": "wide"})
	s.True(res.IsError)
	s.Contains(resultText(res), `"wide"`)

	res = callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "pods", "name": "web-1", "format": "json"})
	var env struct {
		Data describeData `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &env))
	s.NotContains(env.Data.Object, "dnsPolicy", "JSON summary carries the cleaned object")
}

func (s *compactTestSuite) TestGetResourcesWideAndFullYAML() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods": {Body: tableDoc(s.T(), "", nil, []string{"Name", "Status"}, []string{"web-1", "Running"})},
	})
	for _, output := range []string{"summary", "wide"} {
		text := resultText(callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "output": output}))
		s.Contains(text, "NAME\tSTATUS\nweb-1\tRunning", output)
	}

	list := listBody(s.T(), "PodList", objDoc("Pod", "web-1", "p1", ""))
	cs, _ = serveTools(s.T(), Options{}, map[string]stubResponse{"/api/v1/namespaces/default/pods": list})
	text := resultText(callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "output": "full"}))
	s.Contains(text, "items:")
	s.Contains(text, "name: web-1")
	s.NotContains(text, `"name"`, "YAML, not JSON")

	cs, _ = serveTools(s.T(), Options{}, map[string]stubResponse{podPath: {Body: jsonBody(s.T(), objDoc("Pod", "web-1", "p1", ""))}})
	text = resultText(callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "name": "web-1", "output": "full"}))
	s.True(strings.Contains(text, "kind: Pod") && strings.Contains(text, "name: web-1"), text)
}

func (s *compactTestSuite) TestAPIResourcesNameContainsAndFormat() {
	all := []APIResource{
		{Name: "pods", Kind: "Pod", ShortNames: []string{"po"}},
		{Name: "deployments", Kind: "Deployment", ShortNames: []string{"deploy"}},
		{Name: "certificates", Kind: "Certificate", ShortNames: []string{"cert", "certs"}},
	}
	s.Len(filterByName(all, ""), 3)
	s.Equal([]string{"pods"}, names(filterByName(all, "PO")))
	s.Equal([]string{"deployments"}, names(filterByName(all, "ployment")))
	s.Equal([]string{"certificates"}, names(filterByName(all, "certs")))
	s.Empty(filterByName(all, "nope"))

	cs, _ := serveTools(s.T(), Options{}, nil)
	res := callTool(s.T(), cs, ToolAPIResources, map[string]any{"name_contains": "pod"})
	s.False(res.IsError, resultText(res))
	s.Contains(resultText(res), "pods")
	s.NotContains(resultText(res), "deployments")
	res = callTool(s.T(), cs, ToolAPIResources, map[string]any{"format": "yaml"})
	s.True(res.IsError)
}

func names(rs []APIResource) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Name
	}
	return out
}

// ---- workloads, normalisation, describe events, object errors -----------------

func (s *compactTestSuite) TestNormalizeMessage() {
	s.Equal(`Get "http://<ip>/health": dial tcp <ip>: refused`,
		normalizeMessage(`Get "http://10.5.213.19:8080/health": dial tcp 10.5.223.182:8080: refused`))
	s.Equal("claim <uuid>", normalizeMessage("claim 6bef9449-c502-4f91-89fa-371755dc2cb1"))
	s.Equal("Pod=engvis/updater-<id>", normalizeMessage("Pod=engvis/updater-29948720-w7z4p"))
	s.Equal("Pod=ns/web-<id>", normalizeMessage("Pod=ns/web-76759fdd48-nsh45"))
	s.Equal("job-<id> done", normalizeMessage("job-29948720 done"))
	s.Equal("started container-runtime-agent", normalizeMessage("started container-runtime-agent"), "words without digits are kept")
}

func (s *compactTestSuite) TestGroupEventsMergesVolatileMessagesAndFlagsVaries() {
	events := []corev1.Event{
		s.event("Unhealthy", "Warning", "dial tcp 10.0.0.1:80 refused", "a", 1, "2026-01-01T10:00:00Z", "2026-01-01T10:00:00Z"),
		s.event("Unhealthy", "Warning", "dial tcp 10.0.0.2:80 refused", "b", 1, "2026-01-01T10:05:00Z", "2026-01-01T10:05:00Z"),
		s.event("Unhealthy", "Warning", "dial tcp 10.0.0.2:80 refused", "b", 1, "2026-01-01T10:01:00Z", "2026-01-01T10:01:00Z"),
	}
	groups := groupEvents(events)
	s.Require().Len(groups, 1)
	s.True(groups[0].Varies)
	s.Equal("dial tcp 10.0.0.2:80 refused", groups[0].Message, "the most recent raw message is shown")
	s.Equal(int32(3), groups[0].Count)
	s.Contains(renderEventGroups(groups), "refused [varies; latest shown]")

	same := groupEvents(events[1:2])
	s.False(same[0].Varies)
	s.NotContains(renderEventGroups(same), "varies")
}

func (s *compactTestSuite) TestDescribeEventsGroupWhenLong() {
	var events []corev1.Event
	for i := 0; i < 7; i++ {
		events = append(events, s.event("Blocked", "Normal", fmt.Sprintf("Pod=ns/job-%d-abcde", 29948700+i), "n", 1, "2026-01-01T10:00:00Z", fmt.Sprintf("2026-01-01T10:0%d:00Z", i)))
	}
	out := renderDescribeEvents(events)
	s.Contains(out, "COUNT\tFIRST")
	s.Contains(out, "(7 events grouped into 1; k8s_get_events group_by=none for the timeline)")
	short := renderDescribeEvents(events[:5])
	s.Contains(short, "LAST SEEN\tTYPE")
	s.NotContains(short, "grouped into")
}

func (s *compactTestSuite) TestToObjectErrorNamesTheObject() {
	ci := ContextInfo{Name: "ctx"}
	notFound := &APIError{Reason: "NotFound", Message: "the server could not find the requested resource", Verb: "get"}
	err := toObjectError(ci, notFound, "get", "pods", "ns", "web-9")
	var apiErr *APIError
	s.Require().ErrorAs(err, &apiErr)
	s.Equal(`pods "web-9" not found in namespace "ns"`, apiErr.Message)
	s.Equal("NotFound", apiErr.Reason)

	cluster := toObjectError(ci, &APIError{Reason: "NotFound", Message: "nope"}, "get", "nodes", "", "n1")
	s.Require().ErrorAs(cluster, &apiErr)
	s.Equal(`nodes "n1" not found`, apiErr.Message)

	named := &APIError{Reason: "NotFound", Message: `pods "web-9" not found`}
	s.Require().ErrorAs(toObjectError(ci, named, "get", "pods", "ns", "web-9"), &apiErr)
	s.Equal(`pods "web-9" not found in namespace "ns"`, apiErr.Message, "the namespace is appended to a named message")

	both := &APIError{Reason: "NotFound", Message: `pods "web-9" not found in namespace "ns"`}
	s.Require().ErrorAs(toObjectError(ci, both, "get", "pods", "ns", "web-9"), &apiErr)
	s.Equal(`pods "web-9" not found in namespace "ns"`, apiErr.Message, "the namespace is not duplicated")

	s.Require().ErrorAs(toObjectError(ci, named, "get", "nodes", "", "web-9"), &apiErr)
	s.Equal(`pods "web-9" not found`, apiErr.Message, "cluster-scoped messages are kept")

	forbidden := &APIError{Reason: "Forbidden", Message: "no"}
	s.Require().ErrorAs(toObjectError(ci, forbidden, "get", "pods", "ns", "web-9"), &apiErr)
	s.Equal("no", apiErr.Message)
	s.Require().ErrorAs(toObjectError(ci, notFound, "list", "pods", "ns", ""), &apiErr)
	s.Equal("the server could not find the requested resource", apiErr.Message, "lists keep the original message")
}

func (s *compactTestSuite) TestGetNotFoundNamesObjectEndToEnd() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		podPath: {Status: 404, Body: statusBody(404, "NotFound", "the server could not find the requested resource")},
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "name": "web-1", "output": "full"})
	s.True(res.IsError)
	s.Contains(resultText(res), `pods "web-1" not found in namespace "default"`)
}

func (s *compactTestSuite) TestQuantitiesDropZeroHugepagesAndEmpty() {
	rl := corev1.ResourceList{"cpu": resource.MustParse("4"), "hugepages-2Mi": resource.MustParse("0"), "hugepages-1Gi": resource.MustParse("0")}
	s.Equal("cpu=4", quantities(rl))
	s.Equal("none", quantities(corev1.ResourceList{"hugepages-2Mi": resource.MustParse("0")}))
	s.Equal("hugepages-2Mi=2Mi", quantities(corev1.ResourceList{"hugepages-2Mi": resource.MustParse("2Mi")}))
}

func (s *compactTestSuite) container() corev1.Container {
	return corev1.Container{Name: "app", Image: "reg/app:v1", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"cpu": resource.MustParse("100m")}}}
}

func (s *compactTestSuite) TestRenderDeploymentSummary() {
	two := int32(2)
	deadline := int32(600)
	surge := intstr.FromString("25%")
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns", Name: "web", Labels: map[string]string{"app": "web"},
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "3", "meta.helm.sh/release-name": "rel"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &two, ProgressDeadlineSeconds: &deadline, Paused: true,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType, RollingUpdate: &appsv1.RollingUpdateDeployment{MaxSurge: &surge}},
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{InitContainers: []corev1.Container{{Name: "init", Image: "busybox"}}, Containers: []corev1.Container{s.container()}}},
		},
		Status: appsv1.DeploymentStatus{
			UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1, UnavailableReplicas: 1,
			Conditions: []appsv1.DeploymentCondition{
				{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
				{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded", Message: "stuck"},
				{Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue, Reason: "FailedCreate", Message: "quota"},
			},
		},
	}
	out := renderDeploymentSummary(d)
	for _, want := range []string{
		"Deployment ns/web", "Owner: Helm release rel", "Revision: 3", "Labels: app=web",
		"Replicas: desired=2 updated=1 ready=1 available=1 unavailable=1",
		"Strategy: RollingUpdate maxSurge=25%  minReadySeconds=0  progressDeadline=600s  paused=true",
		"Selector: app=web", "Conditions: Available=True Progressing=False ReplicaFailure=True",
		"abnormal Progressing: ProgressDeadlineExceeded stuck", "abnormal ReplicaFailure: FailedCreate quota",
		"Pod template:", "init  image=busybox", "app  image=reg/app:v1", "requests: cpu=100m  limits: none",
	} {
		s.Contains(out, want)
	}
	s.NotContains(out, "abnormal Available")

	bare := renderDeploymentSummary(&appsv1.Deployment{})
	s.Contains(bare, "Replicas: desired=1")
	s.Contains(bare, "Selector: none")
	s.Contains(bare, "Conditions: none")
	s.NotContains(bare, "Revision")
	s.Equal(int32(0), deref(nil))
}

func (s *compactTestSuite) TestRenderStatefulSetSummary() {
	class := "gp3"
	three := int32(3)
	st := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "db", OwnerReferences: []metav1.OwnerReference{{Kind: "Thing", Name: "t"}}},
		Spec: appsv1.StatefulSetSpec{
			Replicas: &three, ServiceName: "db-hl", PodManagementPolicy: appsv1.OrderedReadyPodManagement,
			UpdateStrategy: appsv1.StatefulSetUpdateStrategy{Type: appsv1.RollingUpdateStatefulSetStrategyType},
			Selector:       &metav1.LabelSelector{MatchLabels: map[string]string{"app": "db"}},
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{
				{ObjectMeta: metav1.ObjectMeta{Name: "data"}, Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &class,
					Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{"storage": resource.MustParse("10Gi")}}}},
				{ObjectMeta: metav1.ObjectMeta{Name: "logs"}},
			},
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{s.container()}}},
		},
		Status: appsv1.StatefulSetStatus{CurrentReplicas: 2, UpdatedReplicas: 1, ReadyReplicas: 2, AvailableReplicas: 2, CurrentRevision: "db-1", UpdateRevision: "db-2",
			Conditions: []appsv1.StatefulSetCondition{{Type: "Odd", Status: corev1.ConditionFalse, Reason: "R", Message: "M"}}},
	}
	out := renderStatefulSetSummary(st)
	for _, want := range []string{"StatefulSet ns/db", "Owner: Thing/t", "Service: db-hl",
		"Replicas: desired=3 current=2 updated=1 ready=2 available=2",
		"Update: RollingUpdate  podManagement=OrderedReady  revisions: current=db-1 update=db-2",
		"Volume claim: data storage=10Gi class=gp3", "Volume claim: logs none class=default", "abnormal Odd: R M"} {
		s.Contains(out, want)
	}
	s.Contains(renderStatefulSetSummary(&appsv1.StatefulSet{}), "desired=1")
}

func (s *compactTestSuite) TestRenderDaemonSetSummary() {
	d := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "agent"},
		Spec: appsv1.DaemonSetSpec{
			UpdateStrategy: appsv1.DaemonSetUpdateStrategy{Type: appsv1.RollingUpdateDaemonSetStrategyType},
			Template:       corev1.PodTemplateSpec{Spec: corev1.PodSpec{NodeSelector: map[string]string{"pool": "x"}, Containers: []corev1.Container{s.container()}}},
		},
		Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 5, CurrentNumberScheduled: 5, UpdatedNumberScheduled: 4, NumberReady: 3, NumberAvailable: 3, NumberUnavailable: 2, NumberMisscheduled: 1,
			Conditions: []appsv1.DaemonSetCondition{{Type: "X", Status: corev1.ConditionTrue}}},
	}
	out := renderDaemonSetSummary(d)
	s.Contains(out, "Pods: desired=5 current=5 updated=4 ready=3 available=3 unavailable=2 misscheduled=1")
	s.Contains(out, "Update: RollingUpdate")
	s.Contains(out, "Node selector: pool=x")
	s.Contains(out, "Selector: none")
	s.NotContains(renderDaemonSetSummary(&appsv1.DaemonSet{}), "Node selector")
}

func (s *compactTestSuite) TestRenderJobAndCronJobSummary() {
	one, six := int32(1), int32(6)
	start := metav1.NewTime(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC))
	j := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "j", OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "cj"}}},
		Spec:       batchv1.JobSpec{Completions: &one, BackoffLimit: &six, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{s.container()}}}},
		Status: batchv1.JobStatus{Active: 0, Succeeded: 0, Failed: 6, StartTime: &start,
			Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", Message: "too many"}}},
	}
	out := renderJobSummary(j)
	for _, want := range []string{"Job ns/j", "Owner: CronJob/cj", "completions=1 parallelism=- backoffLimit=6 activeDeadline=-s",
		"active=0 succeeded=0 failed=6 ready=-  started=2026-01-01T10:00:00Z completed=-", "abnormal Failed: BackoffLimitExceeded too many"} {
		s.Contains(out, want)
	}

	suspend := true
	keep := int32(3)
	c := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "cj"},
		Spec: batchv1.CronJobSpec{Schedule: "*/2 * * * *", Suspend: &suspend, ConcurrencyPolicy: batchv1.ForbidConcurrent, SuccessfulJobsHistoryLimit: &keep,
			JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{s.container()}}}}}},
		Status: batchv1.CronJobStatus{LastScheduleTime: &start, Active: []corev1.ObjectReference{{Name: "j"}}},
	}
	out = renderCronJobSummary(c)
	for _, want := range []string{"CronJob ns/cj", "Schedule: */2 * * * *  timezone=-  suspend=true  concurrency=Forbid", "keepSuccessful=3 keepFailed=-",
		"active=1 lastSchedule=2026-01-01T10:00:00Z lastSuccessful=-", "app  image=reg/app:v1"} {
		s.Contains(out, want)
	}
	s.Contains(renderCronJobSummary(&batchv1.CronJob{}), "suspend=false")
}

func (s *compactTestSuite) TestSummarizeObjectDispatchesWorkloads() {
	for kind, apiVersion := range map[string]string{
		"Deployment": "apps/v1", "StatefulSet": "apps/v1", "DaemonSet": "apps/v1", "Job": "batch/v1", "CronJob": "batch/v1",
	} {
		obj := map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": map[string]any{"name": "w", "namespace": "n"}}
		s.Contains(summarizeObject(obj), kind+" n/w", kind)
		bad := map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": "oops"}
		s.Contains(summarizeObject(bad), "# summary view:", kind+" falls back to YAML")
	}
}

func (s *compactTestSuite) TestShortNodeName() {
	for in, want := range map[string]string{
		"ip-10-5-1-2.us-west-2.compute.internal": "ip-10-5-1-2",
		"node1.example.com":                      "node1.example.com",
		"10.0.0.1":                               "10.0.0.1",
		"":                                       "",
		".internal":                              ".internal",
		"10.0.0.1.internal":                      "10.0.0.1.internal",
		"12345.internal":                         "12345.internal",
	} {
		s.Equal(want, shortNodeName(in), in)
	}
}

func (s *compactTestSuite) TestPodSummaryUsesShortNodeNameAndWideTableKeepsFull() {
	const full = "ip-10-5-1-2.us-west-2.compute.internal"
	pod := s.pod()
	pod.Spec.NodeName = full
	out := renderPodSummary(pod)
	s.Contains(out, "Node: ip-10-5-1-2  IP:")
	s.NotContains(out, full)

	table := &Table{
		Columns: []TableColumn{{Name: "Name"}, {Name: "Node", Priority: 1}},
		Rows:    []TableRow{{Cells: []any{"web-1", full}}},
	}
	rows, _ := compactTable(table, true)
	s.Equal([][]string{{"NAME", "NODE"}, {"web-1", full}}, rows)
}

func (s *compactTestSuite) TestConditionLinesShowRolloutReasonOnly() {
	rolling := conditionLines([]condition{{"Available", "True", "", ""}, {"Progressing", "True", "ReplicaSetUpdated", "rs is progressing"}})
	s.Equal([]string{"Conditions: Available=True Progressing=True", "  Progressing: ReplicaSetUpdated rs is progressing"}, rolling)

	settled := conditionLines([]condition{{"Progressing", "True", "NewReplicaSetAvailable", "rs has successfully progressed"}})
	s.Equal([]string{"Conditions: Progressing=True"}, settled)

	failing := conditionLines([]condition{{"Available", "False", "MinimumReplicasUnavailable", "not enough"}})
	s.Equal("  abnormal Available: MinimumReplicasUnavailable not enough", failing[1])
}

func (s *compactTestSuite) TestProbeTextHTTPPath() {
	http := func(path string, port intstr.IntOrString) *corev1.Probe {
		return &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: path, Port: port}}, PeriodSeconds: 10, TimeoutSeconds: 1, FailureThreshold: 3}
	}
	const timing = " every 10s timeout 1s fail>=3"
	for _, tc := range []struct {
		name  string
		probe *corev1.Probe
		want  string
	}{
		{"relative path gets a slash", http("ready", intstr.FromInt32(4337)), "    readiness: GET :4337/ready" + timing},
		{"absolute path is kept", http("/ready", intstr.FromInt32(4337)), "    readiness: GET :4337/ready" + timing},
		{"extra slashes collapse", http("//ready", intstr.FromInt32(4337)), "    readiness: GET :4337/ready" + timing},
		{"empty path renders no path", http("", intstr.FromInt32(4337)), "    readiness: GET :4337" + timing},
		{"named port", http("/health", intstr.FromString("http")), "    readiness: GET :http/health" + timing},
		{"tcp unchanged", &corev1.Probe{ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(80)}}}, "    readiness: tcp :80 every 0s timeout 0s fail>=0"},
		{"exec unchanged", &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"cat", "/ok"}}}}, "    readiness: exec cat /ok every 0s timeout 0s fail>=0"},
		{"grpc unchanged", &corev1.Probe{ProbeHandler: corev1.ProbeHandler{GRPC: &corev1.GRPCAction{Port: 9090}}}, "    readiness: grpc :9090 every 0s timeout 0s fail>=0"},
		{"no handler", &corev1.Probe{}, "    readiness: custom every 0s timeout 0s fail>=0"},
	} {
		s.Equal(tc.want, probeText("readiness", tc.probe), tc.name)
	}
	s.Empty(probeText("readiness", nil))
}

func (s *compactTestSuite) TestSummariesRenderProbePathWithLeadingSlash() {
	probe := &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "ready", Port: intstr.FromInt32(4337)}}}
	pod := s.pod()
	pod.Spec.Containers[0].ReadinessProbe = probe
	s.Contains(renderPodSummary(pod), "readiness: GET :4337/ready")

	c := s.container()
	c.ReadinessProbe = probe
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "web"},
		Spec:       appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{c}}}},
	}
	s.Contains(renderDeploymentSummary(d), "readiness: GET :4337/ready")
}
