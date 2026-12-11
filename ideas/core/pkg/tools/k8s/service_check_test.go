package k8s

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

type serviceCheckTestSuite struct {
	suite.Suite
}

func TestServiceCheckSuite(t *testing.T) { suite.Run(t, new(serviceCheckTestSuite)) }

// webService is a ClusterIP Service selecting app=web with one port 80 -> target.
func webService(target intstr.IntOrString) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"},
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeClusterIP, ClusterIP: "10.0.0.7", Selector: map[string]string{"app": "web"},
			Ports: []corev1.ServicePort{{Name: "http", Port: 80, TargetPort: target, Protocol: corev1.ProtocolTCP}},
		},
	}
}

// webPod is a scheduled pod declaring container port 8080 named http.
func webPod(name string, ready bool) corev1.Pod {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: corev1.PodSpec{NodeName: "node-a", Containers: []corev1.Container{{
			Name: "app", Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}},
		}}},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: status, Reason: "ContainersNotReady"}},
		},
	}
}

// crashing makes pod wait in CrashLoopBackOff.
func crashing(pod corev1.Pod) corev1.Pod {
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
	}}
	return pod
}

// slice builds an EndpointSlice with the given ready and not-ready endpoint counts.
func slice(ready, notReady, terminating int) discoveryv1.EndpointSlice {
	flag := func(v bool) *bool { return &v }
	var eps []discoveryv1.Endpoint
	for range ready {
		eps = append(eps, discoveryv1.Endpoint{Conditions: discoveryv1.EndpointConditions{Ready: flag(true)}})
	}
	for range notReady {
		eps = append(eps, discoveryv1.Endpoint{Conditions: discoveryv1.EndpointConditions{Ready: flag(false)}})
	}
	for range terminating {
		eps = append(eps, discoveryv1.Endpoint{Conditions: discoveryv1.EndpointConditions{Ready: flag(false), Terminating: flag(true)}})
	}
	return discoveryv1.EndpointSlice{Endpoints: eps}
}

func (s *serviceCheckTestSuite) TestCheckService() {
	named := intstr.FromString("http")
	num := intstr.FromInt32(8080)
	noSelector := webService(num)
	noSelector.Spec.Selector = nil
	headless := webService(num)
	headless.Spec.ClusterIP = corev1.ClusterIPNone
	external := webService(num)
	external.Spec = corev1.ServiceSpec{Type: corev1.ServiceTypeExternalName, ExternalName: "db.example.com"}
	otherPort := webPod("web-2", true)
	otherPort.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 9090}}
	numericOnly := webPod("web-1", true)
	numericOnly.Spec.Containers[0].Ports = nil

	cases := []struct {
		name     string
		svc      *corev1.Service
		slices   []discoveryv1.EndpointSlice
		pods     []corev1.Pod
		verdict  string
		findings []serviceFinding
	}{
		{"healthy", webService(named), []discoveryv1.EndpointSlice{slice(2, 0, 0)}, []corev1.Pod{webPod("web-1", true), webPod("web-2", true)}, serviceOK, nil},
		{"external name", external, nil, nil, serviceOK, []serviceFinding{{severityInfo, "ExternalName service: a DNS alias to db.example.com; there are no endpoints or pods to check"}}},
		{"headless", headless, []discoveryv1.EndpointSlice{slice(1, 0, 0)}, []corev1.Pod{webPod("web-1", true)}, serviceOK,
			[]serviceFinding{{severityInfo, "headless service: no virtual IP, DNS returns the ready pod addresses directly"}}},
		{"no selector with slices", noSelector, []discoveryv1.EndpointSlice{slice(2, 1, 1)}, nil, serviceOK,
			[]serviceFinding{{severityInfo, "no selector: endpoints are managed manually (1 EndpointSlices, 2 ready, 1 not ready, 1 terminating endpoints)"}}},
		{"no selector without slices", noSelector, nil, nil, serviceOK,
			[]serviceFinding{{severityInfo, "no selector: endpoints are managed manually (0 EndpointSlices, 0 ready, 0 not ready, 0 terminating endpoints)"}}},
		{"selector matches no pods", webService(named), nil, nil, serviceBroken,
			[]serviceFinding{
				{severityProblem, `selector app=web matches no pods in namespace "default"`},
				{severityInfo, `no pod in namespace "default" has label app=web`},
			}},
		{"pods exist, none ready", webService(named), []discoveryv1.EndpointSlice{slice(0, 2, 0)},
			[]corev1.Pod{crashing(webPod("web-1", false)), crashing(webPod("web-2", false))}, serviceBroken,
			[]serviceFinding{{severityProblem, "2 pods match selector app=web but none is ready (web-1: CrashLoopBackOff; web-2: CrashLoopBackOff)"}}},
		{"one of three not ready", webService(named), []discoveryv1.EndpointSlice{slice(2, 1, 0)},
			[]corev1.Pod{webPod("web-1", true), webPod("web-2", true), crashing(webPod("web-3", false))}, serviceDegraded,
			[]serviceFinding{{severityWarning, "1 of 3 pods not ready (web-3: CrashLoopBackOff)"}}},
		{"named targetPort missing", webService(intstr.FromString("metrics")), []discoveryv1.EndpointSlice{slice(1, 0, 0)},
			[]corev1.Pod{webPod("web-1", true)}, serviceBroken,
			[]serviceFinding{{severityProblem, `port "http" (80): named targetPort "metrics" is not declared by any matching pod`}}},
		{"named targetPort on some pods only", webService(named), []discoveryv1.EndpointSlice{slice(2, 0, 0)},
			[]corev1.Pod{otherPort, webPod("web-1", true)}, serviceOK, nil},
		{"numeric targetPort undeclared", webService(num), []discoveryv1.EndpointSlice{slice(1, 0, 0)},
			[]corev1.Pod{numericOnly}, serviceDegraded,
			[]serviceFinding{{severityWarning, `port "http" (80): targetPort 8080 is not declared as a container port by any matching pod (declaring ports is optional)`}}},
		{"ready pods, empty slices", webService(named), nil, []corev1.Pod{webPod("web-1", true)}, serviceDegraded,
			[]serviceFinding{{severityWarning, "ready pods exist but the EndpointSlices list no ready endpoints (0 EndpointSlices, 0 ready, 0 not ready, 0 terminating endpoints); the endpoint controller may be lagging"}}},
	}
	for _, tc := range cases {
		got := checkService(tc.svc, tc.slices, tc.pods)
		s.Equal(tc.verdict, got.Verdict, tc.name)
		s.Equal(append([]serviceFinding{}, tc.findings...), got.Findings, tc.name)
	}
}

func (s *serviceCheckTestSuite) TestNumericTargetPortDeclared() {
	got := checkService(webService(intstr.FromInt32(8080)), []discoveryv1.EndpointSlice{slice(1, 0, 0)}, []corev1.Pod{webPod("web-1", true)})
	s.Equal(serviceOK, got.Verdict)
	s.Empty(got.Findings)
}

func (s *serviceCheckTestSuite) TestUnsetTargetPortDefaultsToPort() {
	svc := webService(intstr.IntOrString{})
	svc.Spec.Ports[0].Port = 8080
	svc.Spec.Ports[0].Name = ""
	got := checkService(svc, []discoveryv1.EndpointSlice{slice(1, 0, 0)}, []corev1.Pod{webPod("web-1", true)})
	s.Equal(serviceOK, got.Verdict)
	s.Equal("8080", got.Service.Ports[0].TargetPort)
}

func (s *serviceCheckTestSuite) TestFindingsAreOrderedAndVerdictIsWorst() {
	svc := webService(intstr.FromString("metrics"))
	svc.Spec.ClusterIP = corev1.ClusterIPNone
	pods := []corev1.Pod{webPod("web-1", true), crashing(webPod("web-2", false))}
	got := checkService(svc, []discoveryv1.EndpointSlice{slice(1, 0, 0)}, pods)
	s.Equal(serviceBroken, got.Verdict)
	var severities []string
	for _, f := range got.Findings {
		severities = append(severities, f.Severity)
	}
	s.Equal([]string{severityProblem, severityWarning, severityInfo}, severities)
}

func (s *serviceCheckTestSuite) TestPodNotReadyReasons() {
	unscheduled := webPod("a", false)
	unscheduled.Spec.NodeName = ""
	terminated := webPod("b", false)
	terminated.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled"}}}}
	initWaiting := webPod("c", false)
	initWaiting.Status.InitContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}}
	bare := webPod("d", false)
	bare.Status.Conditions = nil
	for pod, want := range map[*corev1.Pod]string{
		&unscheduled: "not scheduled", &terminated: "OOMKilled", &initWaiting: "PodInitializing", &bare: "not ready",
	} {
		s.Equal(want, podNotReadyReason(pod), pod.Name)
	}
	cond := webPod("e", false)
	s.Equal("ContainersNotReady", podNotReadyReason(&cond))
}

func (s *serviceCheckTestSuite) TestUnscheduledPodShowsSchedulerReason() {
	pod := webPod("a", false)
	pod.Spec.NodeName = ""
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable",
		Message: "0/5 nodes are available:\n 5 Insufficient cpu."}}
	s.Equal("not scheduled: Unschedulable: 0/5 nodes are available: 5 Insufficient cpu.", podNotReadyReason(&pod))
	pod.Status.Conditions[0].Message = strings.Repeat("x", 300)
	got := podNotReadyReason(&pod)
	s.Len([]rune(got), len("not scheduled: ")+maxUnscheduledText)
	s.True(strings.HasSuffix(got, "..."))
	pod.Status.Conditions[0].Message = ""
	s.Equal("not scheduled: Unschedulable", podNotReadyReason(&pod))
}

func (s *serviceCheckTestSuite) TestPartialEndpointMismatchWarns() {
	pods := []corev1.Pod{webPod("web-1", true), webPod("web-2", true), webPod("web-3", true)}
	got := checkService(webService(intstr.FromString("http")), []discoveryv1.EndpointSlice{slice(1, 0, 0)}, pods)
	s.Equal(serviceDegraded, got.Verdict)
	s.Equal([]serviceFinding{{severityWarning, "3 pods are ready but the EndpointSlices list only 1 ready endpoints (1 EndpointSlices, 1 ready, 0 not ready, 0 terminating endpoints); the endpoint controller may be lagging"}}, got.Findings)
	got = checkService(webService(intstr.FromString("http")), []discoveryv1.EndpointSlice{slice(3, 0, 0)}, pods)
	s.Equal(serviceOK, got.Verdict)
}

func (s *serviceCheckTestSuite) TestSummarizeServiceDefaultsTypeAndProtocol() {
	svc := webService(intstr.FromInt32(8080))
	svc.Spec.Type = ""
	svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: "dns", Port: 53, Protocol: corev1.ProtocolUDP})
	svc.Spec.Ports[0].Protocol = ""
	sum := summarizeService(svc)
	s.Equal("ClusterIP", sum.Type)
	s.Equal("TCP", sum.Ports[0].Protocol)
	s.Equal("UDP", sum.Ports[1].Protocol)
	s.Equal(corev1.ProtocolSCTP, portProtocol(corev1.ProtocolSCTP))
}

func (s *serviceCheckTestSuite) TestDeclaresPortCountsOnlySidecarInitContainers() {
	always := corev1.ContainerRestartPolicyAlways
	port := intstr.FromInt32(9090)
	pod := corev1.Pod{Spec: corev1.PodSpec{InitContainers: []corev1.Container{
		{Name: "init", Ports: []corev1.ContainerPort{{ContainerPort: 9090}}},
	}}}
	s.False(declaresPort([]corev1.Pod{pod}, port))
	pod.Spec.InitContainers[0].RestartPolicy = &always
	s.True(declaresPort([]corev1.Pod{pod}, port))
}

func (s *serviceCheckTestSuite) TestReasonListIsCapped() {
	var pods []corev1.Pod
	for i := range 5 {
		pods = append(pods, crashing(webPod(fmt.Sprintf("web-%d", i), false)))
	}
	got := checkService(webService(intstr.FromString("http")), nil, pods)
	s.Contains(got.Findings[0].Message, "web-2: CrashLoopBackOff; +2 more")
	s.NotContains(got.Findings[0].Message, "web-3")
}

func (s *serviceCheckTestSuite) TestSliceCountsTreatMissingReadyAsReady() {
	sl := discoveryv1.EndpointSlice{Endpoints: []discoveryv1.Endpoint{{}}}
	s.Equal(sliceSummary{Slices: 2, Ready: 3, NotReady: 1, Terminating: 1}, summarizeSlices([]discoveryv1.EndpointSlice{sl, slice(2, 1, 1)}))
}

func (s *serviceCheckTestSuite) TestReadFailuresBecomeWarnings() {
	svc := webService(intstr.FromString("http"))
	got := analyzeService(svc, nil, nil, serviceReads{slicesErr: errors.New("forbidden\n  by policy"), podsErr: errors.New("boom")})
	s.Equal(serviceDegraded, got.Verdict)
	s.Equal([]serviceFinding{
		{severityWarning, "could not read EndpointSlices: forbidden by policy"},
		{severityWarning, "could not read pods: boom"},
	}, got.Findings)

	got = analyzeService(svc, nil, []corev1.Pod{webPod("web-1", true)}, serviceReads{slicesErr: errors.New("boom")})
	s.Equal([]serviceFinding{{severityWarning, "could not read EndpointSlices: boom"}}, got.Findings)

	noSel := webService(intstr.FromString("http"))
	noSel.Spec.Selector = nil
	got = analyzeService(noSel, nil, nil, serviceReads{slicesErr: errors.New("boom")})
	s.Equal([]serviceFinding{{severityWarning, "could not read EndpointSlices: boom"}}, got.Findings)
}

func (s *serviceCheckTestSuite) TestRender() {
	pods := make([]corev1.Pod, 23)
	for i := range pods {
		pods[i] = webPod(fmt.Sprintf("web-%02d", i), true)
	}
	pods[1] = crashing(webPod("web-01", false))
	text := renderServiceCheck(checkService(webService(intstr.FromString("http")), []discoveryv1.EndpointSlice{slice(22, 1, 0)}, pods))
	lines := strings.Split(text, "\n")
	s.Equal("DEGRADED: Service web in namespace default", lines[0])
	s.Contains(text, "[warning] 1 of 23 pods not ready (web-01: CrashLoopBackOff)")
	s.Contains(text, "type: ClusterIP  clusterIP: 10.0.0.7  selector: app=web")
	s.Contains(text, "port: http 80 -> http/TCP")
	s.Contains(text, "endpoints: 1 EndpointSlices, 22 ready, 1 not ready, 0 terminating endpoints")
	s.Contains(text, "pod: web-01  Running  not ready: CrashLoopBackOff")
	s.Contains(text, "pod: web-19  Running  ready")
	s.NotContains(text, "pod: web-20")
	s.Equal("+3 more pods", lines[len(lines)-1])
	s.Equal(20, strings.Count(text, "\npod: "))

	ok := renderServiceCheck(checkService(webService(intstr.FromString("http")), []discoveryv1.EndpointSlice{slice(1, 0, 0)}, []corev1.Pod{webPod("web-1", true)}))
	s.Equal("OK: Service web in namespace default\nno findings", strings.Join(strings.Split(ok, "\n")[:2], "\n"))
}

const (
	servicePath = "/api/v1/namespaces/default/services/web"
	slicesPath  = "/apis/discovery.k8s.io/v1/namespaces/default/endpointslices"
	svcPodsPath = "/api/v1/namespaces/default/pods"
)

// serviceDoc is a Service body selecting app=web.
func serviceDoc(name string, extra map[string]any) map[string]any {
	spec := map[string]any{
		"type": "ClusterIP", "clusterIP": "10.0.0.7", "selector": map[string]any{"app": "web"},
		"ports": []any{map[string]any{"name": "http", "port": 80, "targetPort": "http", "protocol": "TCP"}},
	}
	for k, v := range extra {
		spec[k] = v
	}
	return map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": name, "namespace": "default"}, "spec": spec}
}

// inNamespace sets the namespace of doc.
func inNamespace(doc map[string]any, ns string) map[string]any {
	doc["metadata"].(map[string]any)["namespace"] = ns
	return doc
}

// podDoc is a ready pod declaring port http.
func podDoc(name string) map[string]any {
	return map[string]any{
		"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": name, "namespace": "default"},
		"spec": map[string]any{"nodeName": "node-a", "containers": []any{map[string]any{
			"name": "app", "ports": []any{map[string]any{"name": "http", "containerPort": 8080}},
		}}},
		"status": map[string]any{"phase": "Running", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}
}

// sliceDoc is an EndpointSlice with n ready endpoints.
func sliceDoc(n int) map[string]any {
	eps := make([]any, n)
	for i := range eps {
		eps[i] = map[string]any{"addresses": []any{fmt.Sprintf("10.1.0.%d", i+1)}, "conditions": map[string]any{"ready": true}}
	}
	return map[string]any{"apiVersion": "discovery.k8s.io/v1", "kind": "EndpointSlice", "addressType": "IPv4",
		"metadata": map[string]any{"name": "web-abc", "namespace": "default"}, "endpoints": eps}
}

// checkText returns the tool text without the context preamble line.
func checkText(res *mcp.CallToolResult) string {
	_, body, _ := strings.Cut(resultText(res), "\n")
	return body
}

func (s *serviceCheckTestSuite) routes(svc map[string]any, rest map[string]stubResponse) map[string]stubResponse {
	routes := map[string]stubResponse{servicePath: {Body: jsonBody(s.T(), svc)}}
	for k, v := range rest {
		routes[k] = v
	}
	return routes
}

func (s *serviceCheckTestSuite) TestHandlerHappyPath() {
	cs, api := serveTools(s.T(), Options{}, s.routes(serviceDoc("web", nil), map[string]stubResponse{
		slicesPath:  listBody(s.T(), "EndpointSliceList", sliceDoc(2)),
		svcPodsPath: listBody(s.T(), "PodList", podDoc("web-1"), podDoc("web-2")),
	}))
	res := callTool(s.T(), cs, ToolServiceCheck, map[string]any{"service": "web"})
	text := checkText(res)
	s.False(res.IsError, text)
	s.True(strings.HasPrefix(text, "OK: Service web in namespace default\nno findings"), text)
	s.Contains(text, "endpoints: 1 EndpointSlices, 2 ready")
	s.Equal("kubernetes.io/service-name=web", api.queryOf(s.T(), slicesPath).Get("labelSelector"))
	s.Equal("app=web", api.queryOf(s.T(), svcPodsPath).Get("labelSelector"))

	res = callTool(s.T(), cs, ToolServiceCheck, map[string]any{"service": "web", "format": "json"})
	var env struct {
		Data serviceCheck `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &env))
	s.Equal(serviceOK, env.Data.Verdict)
	s.Len(env.Data.Pods, 2)
	s.Equal(2, env.Data.Slices.Ready)
}

func (s *serviceCheckTestSuite) TestHandlerMissingService() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		servicePath: {Status: 404, Body: statusBody(404, "NotFound", `services "web" not found`)},
	})
	res := callTool(s.T(), cs, ToolServiceCheck, map[string]any{"service": "web"})
	s.True(res.IsError)
	s.Contains(resultText(res), "NotFound")
	s.Contains(resultText(res), `"web"`)
	s.Contains(resultText(res), `namespace "default"`)
}

func (s *serviceCheckTestSuite) TestHandlerSliceListFailureIsWarning() {
	cs, _ := serveTools(s.T(), Options{}, s.routes(serviceDoc("web", nil), map[string]stubResponse{
		slicesPath:  {Status: 403, Body: statusBody(403, "Forbidden", "no slices")},
		svcPodsPath: listBody(s.T(), "PodList", podDoc("web-1")),
	}))
	res := callTool(s.T(), cs, ToolServiceCheck, map[string]any{"service": "web"})
	text := checkText(res)
	s.False(res.IsError, text)
	s.True(strings.HasPrefix(text, "DEGRADED:"), text)
	s.Contains(text, "[warning] could not read EndpointSlices:")
	s.NotContains(text, "no ready endpoints")
}

func (s *serviceCheckTestSuite) TestHandlerPodListFailureIsWarning() {
	cs, _ := serveTools(s.T(), Options{}, s.routes(serviceDoc("web", nil), map[string]stubResponse{
		slicesPath:  listBody(s.T(), "EndpointSliceList", sliceDoc(1)),
		svcPodsPath: {Status: 403, Body: statusBody(403, "Forbidden", "no pods")},
	}))
	res := callTool(s.T(), cs, ToolServiceCheck, map[string]any{"service": "web"})
	text := checkText(res)
	s.False(res.IsError, text)
	s.True(strings.HasPrefix(text, "DEGRADED:"), text)
	s.Contains(text, "[warning] could not read pods:")
}

func (s *serviceCheckTestSuite) TestHandlerServiceNamedSecretsIsChecked() {
	cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/services/secrets": {Body: jsonBody(s.T(), serviceDoc("secrets", map[string]any{"selector": nil}))},
		slicesPath: listBody(s.T(), "EndpointSliceList"),
	})
	res := callTool(s.T(), cs, ToolServiceCheck, map[string]any{"service": "secrets"})
	s.False(res.IsError, resultText(res))
	s.Contains(checkText(res), "OK: Service secrets in namespace default")
	s.Contains(checkText(res), "no selector")
	s.Empty(api.requestsTo(svcPodsPath))
}

func (s *serviceCheckTestSuite) TestHandlerExplicitNamespace() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/namespaces/b/services/web": {Body: jsonBody(s.T(), inNamespace(serviceDoc("web", nil), "b"))},
		slicesPath:                          listBody(s.T(), "EndpointSliceList"),
	})
	res := callTool(s.T(), cs, ToolServiceCheck, map[string]any{"service": "web", "namespace": "b"})
	s.False(res.IsError, resultText(res))
	s.Contains(resultText(res), "BROKEN: Service web in namespace b")
}

func (s *serviceCheckTestSuite) TestHandlerExternalNameReadsNothingElse() {
	cs, api := serveTools(s.T(), Options{}, s.routes(map[string]any{
		"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "web"},
		"spec": map[string]any{"type": "ExternalName", "externalName": "db.example.com"},
	}, nil))
	res := callTool(s.T(), cs, ToolServiceCheck, map[string]any{"service": "web"})
	s.False(res.IsError, resultText(res))
	s.Contains(resultText(res), "OK: Service web in namespace default")
	s.Contains(resultText(res), "db.example.com")
	s.NotContains(resultText(res), "endpoints:")
	s.Empty(api.requestsTo(slicesPath))
	s.Empty(api.requestsTo(svcPodsPath))
}

func (s *serviceCheckTestSuite) TestHandlerRejectsBadInput() {
	cs, api := serveTools(s.T(), Options{AllowedNamespaces: []string{"a"}}, nil)
	for _, args := range []map[string]any{{}, {"service": "A_B"}, {"service": "web", "namespace": "A_B"}, {"service": "web", "namespace": "b"}} {
		s.True(callTool(s.T(), cs, ToolServiceCheck, args).IsError, args)
	}
	s.Empty(api.requestsTo("/api/v1/namespaces/b/services/web"))
}

func (s *serviceCheckTestSuite) TestHandlerRejectsUnreadableService() {
	cs, _ := serveTools(s.T(), Options{}, s.routes(map[string]any{
		"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "web"}, "spec": "oops",
	}, nil))
	res := callTool(s.T(), cs, ToolServiceCheck, map[string]any{"service": "web"})
	s.True(res.IsError)
	s.Contains(resultText(res), `reading Service "web"`)
}

// labeledPods returns one pod per name carrying labels.
func labeledPods(labels map[string]string, names ...string) []corev1.Pod {
	var pods []corev1.Pod
	for _, n := range names {
		pods = append(pods, corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: "x", Labels: labels}})
	}
	return pods
}

var fixSelector = map[string]string{"app": "adastra", "fixtest": "on"}

func (s *serviceCheckTestSuite) TestSelectorMissesNearMiss() {
	pods := labeledPods(map[string]string{"app": "adastra"}, "p3", "p1", "p2")
	s.Equal([]serviceFinding{
		{severityInfo, "near miss: 3 pods match all selector labels except fixtest=on (app=adastra): p1, p2, p3"},
		{severityInfo, `no pod in namespace "x" has label fixtest=on`},
	}, selectorMisses(fixSelector, "x", pods))

	s.Contains(selectorMisses(fixSelector, "x", labeledPods(map[string]string{"app": "adastra"}, "a", "b", "c", "d", "e"))[0].Message, ": a, b, c, +2 more")
}

func (s *serviceCheckTestSuite) TestSelectorMissesOnePerMissingLabelMostPodsFirst() {
	sel := map[string]string{"a": "1", "b": "2", "c": "3", "d": "4"}
	var pods []corev1.Pod
	pods = append(pods, labeledPods(map[string]string{"b": "2", "c": "3", "d": "4"}, "miss-a")...)
	pods = append(pods, labeledPods(map[string]string{"a": "1", "c": "3", "d": "4"}, "miss-b1", "miss-b2")...)
	pods = append(pods, labeledPods(map[string]string{"a": "1", "b": "2", "d": "4"}, "miss-c")...)
	pods = append(pods, labeledPods(map[string]string{"a": "1", "b": "2", "c": "3"}, "miss-d1", "miss-d2", "miss-d3")...)
	got := selectorMisses(sel, "x", pods)
	s.Require().Len(got, 3)
	s.Contains(got[0].Message, "3 pods match all selector labels except d=4 (a=1,b=2,c=3): miss-d1, miss-d2, miss-d3")
	s.Contains(got[1].Message, "2 pods match all selector labels except b=2")
	s.Contains(got[2].Message, "1 pod matches all selector labels except a=1")
}

func (s *serviceCheckTestSuite) TestSelectorMissesLabelCarriedByNoPod() {
	pods := labeledPods(map[string]string{"app": "adastr", "fixtest": "on"}, "p1")
	s.Equal([]serviceFinding{
		{severityInfo, "near miss: 1 pod matches all selector labels except app=adastra (fixtest=on): p1"},
		{severityInfo, `no pod in namespace "x" has label app=adastra`},
	}, selectorMisses(fixSelector, "x", pods))
}

func (s *serviceCheckTestSuite) TestSelectorMissesSingleLabelHasNoNearMiss() {
	one := map[string]string{"app": "web"}
	s.Equal([]serviceFinding{{severityInfo, `no pod in namespace "x" has label app=web`}},
		selectorMisses(one, "x", labeledPods(map[string]string{"app": "other"}, "p1")))
	s.Empty(selectorMisses(one, "x", labeledPods(map[string]string{"app": "web"}, "p1")))
}

func (s *serviceCheckTestSuite) TestSelectorMissesTwoMissingIsNotNearMiss() {
	got := selectorMisses(fixSelector, "x", labeledPods(map[string]string{"other": "1"}, "p1"))
	s.Equal([]serviceFinding{
		{severityInfo, `no pod in namespace "x" has label app=adastra`},
		{severityInfo, `no pod in namespace "x" has label fixtest=on`},
	}, got)
}

func (s *serviceCheckTestSuite) TestSelectorMissesDifferentValueCountsAsMissing() {
	got := selectorMisses(fixSelector, "x", labeledPods(map[string]string{"app": "adastra", "fixtest": "off"}, "p1"))
	s.Equal("near miss: 1 pod matches all selector labels except fixtest=on (app=adastra): p1", got[0].Message)
}

func (s *serviceCheckTestSuite) TestSelectorMissesEmptyNamespaceAndSelector() {
	s.Len(selectorMisses(fixSelector, "x", nil), 2)
	s.Nil(selectorMisses(nil, "x", nil))
}

func (s *serviceCheckTestSuite) TestNearMissReadFailureWarnsAndStaysBroken() {
	got := analyzeService(webService(intstr.FromString("http")), nil, nil, serviceReads{namespacePodsErr: errors.New("forbidden\n by policy")})
	s.Equal(serviceBroken, got.Verdict)
	s.Equal([]serviceFinding{
		{severityProblem, `selector app=web matches no pods in namespace "default"`},
		{severityWarning, "could not read pods to look for near misses: forbidden by policy"},
	}, got.Findings)
}

func (s *serviceCheckTestSuite) TestHandlerNearMissReadsNamespacePodsOnlyOnNoMatch() {
	svc := serviceDoc("web", map[string]any{"selector": map[string]any{"app": "web", "fixtest": "on"}})
	cs, api := serveTools(s.T(), Options{}, s.routes(svc, map[string]stubResponse{
		slicesPath:  listBody(s.T(), "EndpointSliceList"),
		svcPodsPath: listBody(s.T(), "PodList"),
	}))
	res := callTool(s.T(), cs, ToolServiceCheck, map[string]any{"service": "web"})
	text := checkText(res)
	s.False(res.IsError, text)
	s.True(strings.HasPrefix(text, "BROKEN:"), text)
	s.Contains(text, `[info] no pod in namespace "default" has label fixtest=on`)
	reqs := api.requestsTo(svcPodsPath)
	s.Require().Len(reqs, 2)
	first, err := url.ParseQuery(reqs[0].Query)
	s.Require().NoError(err)
	second, err := url.ParseQuery(reqs[1].Query)
	s.Require().NoError(err)
	s.NotEmpty(first.Get("labelSelector"))
	s.False(second.Has("labelSelector"), reqs[1].Query)

	cs, api = serveTools(s.T(), Options{}, s.routes(serviceDoc("web", nil), map[string]stubResponse{
		slicesPath:  listBody(s.T(), "EndpointSliceList", sliceDoc(1)),
		svcPodsPath: listBody(s.T(), "PodList", podDoc("web-1")),
	}))
	s.False(callTool(s.T(), cs, ToolServiceCheck, map[string]any{"service": "web"}).IsError)
	s.Len(api.requestsTo(svcPodsPath), 1)
}
