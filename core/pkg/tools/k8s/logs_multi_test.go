package k8s

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type logsMultiTestSuite struct {
	suite.Suite
}

func TestLogsMultiTestSuite(t *testing.T) {
	suite.Run(t, new(logsMultiTestSuite))
}

const podsListPath = "/api/v1/namespaces/default/pods"

// fixturePod describes one pod of a test cluster.
type fixturePod struct {
	name       string
	containers []string
	init       []string
	ready      bool
	restarts   int32
	log        string
}

func (p fixturePod) doc() map[string]any {
	named := func(names []string) []any {
		out := make([]any, len(names))
		for i, n := range names {
			out[i] = map[string]any{"name": n}
		}
		return out
	}
	statuses := make([]any, len(p.containers))
	for i, n := range p.containers {
		st := map[string]any{"name": n, "ready": p.ready, "restartCount": p.restarts}
		if p.restarts > 0 {
			st["lastState"] = map[string]any{"terminated": map[string]any{"reason": "OOMKilled", "exitCode": 137, "finishedAt": "2026-01-01T10:00:00Z"}}
		}
		statuses[i] = st
	}
	phase := "Running"
	return map[string]any{
		"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": p.name, "namespace": "default"},
		"spec":   map[string]any{"containers": named(p.containers), "initContainers": named(p.init)},
		"status": map[string]any{"phase": phase, "containerStatuses": statuses},
	}
}

// routes serves the pods individually, their logs, and the pod list.
func (s *logsMultiTestSuite) routes(pods ...fixturePod) map[string]stubResponse {
	routes := map[string]stubResponse{}
	docs := make([]map[string]any, len(pods))
	for i, p := range pods {
		docs[i] = p.doc()
		routes[podsListPath+"/"+p.name] = stubResponse{Body: jsonBody(s.T(), p.doc())}
		routes[podsListPath+"/"+p.name+"/log"] = stubResponse{Body: p.log}
	}
	routes[podsListPath] = listBody(s.T(), "PodList", docs...)
	return routes
}

func (s *logsMultiTestSuite) call(opts Options, routes map[string]stubResponse, args map[string]any) (string, bool, *fakeAPI) {
	cs, api := serveTools(s.T(), opts, routes)
	res := callTool(s.T(), cs, ToolGetLogs, args)
	return resultText(res), res.IsError, api
}

func (s *logsMultiTestSuite) TestAllContainersOfOnePod() {
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app", "sidecar"}, init: []string{"init-db"}, ready: true, log: "line\n"})
	text, isErr, api := s.call(Options{}, routes, map[string]any{"pod": "web-1", "all_containers": true})
	s.False(isErr, text)
	for _, c := range []string{"init-db", "app", "sidecar"} {
		s.Contains(text, "==> web-1/"+c+" <==")
	}
	s.Less(strings.Index(text, "web-1/init-db"), strings.Index(text, "web-1/app"), "init containers come first")
	s.Equal("50", api.queryOf(s.T(), podsListPath+"/web-1/log").Get("tailLines"), "several containers default to 50 lines each")

	text, isErr, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "all_containers": true, "tail_lines": 7})
	s.False(isErr, text)
	text, isErr, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "all_containers": true, "container": "app"})
	s.True(isErr)
	s.Contains(text, "mutually exclusive")
}

func (s *logsMultiTestSuite) TestAllContainersUnknownPodAndSingleContainerStaysPlain() {
	_, isErr, _ := s.call(Options{}, s.routes(), map[string]any{"pod": "ghost", "all_containers": true})
	s.True(isErr)
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app"}, ready: true, log: "hello\n"})
	text, isErr, _ := s.call(Options{}, routes, map[string]any{"pod": "web-1"})
	s.False(isErr)
	s.NotContains(text, "==>", "a single container keeps the plain format")
	s.Contains(text, "hello")
}

func (s *logsMultiTestSuite) TestWorkloadReadsUnhealthyPodsFirst() {
	routes := s.routes(
		fixturePod{name: "web-a", containers: []string{"app"}, ready: true, log: "a\n"},
		fixturePod{name: "web-b", containers: []string{"app"}, ready: true, restarts: 4, log: "b\n"},
		fixturePod{name: "web-c", containers: []string{"app"}, ready: false, log: "c\n"},
		fixturePod{name: "web-d", containers: []string{"app"}, ready: true, log: "d\n"})
	routes["/apis/apps/v1/namespaces/default/deployments/web"] = stubResponse{Body: jsonBody(s.T(), map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "web", "namespace": "default"},
		"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "web"}}},
	})}
	text, isErr, api := s.call(Options{}, routes, map[string]any{"workload": "deployment/web", "max_pods": 3})
	s.False(isErr, text)
	s.Equal("app=web", api.queryOf(s.T(), podsListPath).Get("labelSelector"))
	order := []int{strings.Index(text, "web-c/app"), strings.Index(text, "web-b/app"), strings.Index(text, "web-a/app")}
	s.Less(order[0], order[1], "not-ready pod first")
	s.Less(order[1], order[2], "then restarted pods, then by name")
	s.NotContains(text, "web-d/app")
	s.Contains(text, "(1 more pods not shown (max_pods=3, unhealthy pods first); raise max_pods)")
	s.Contains(text, "[container restarted 4 times; last termination: OOMKilled exit=137 at 2026-01-01T10:00:00Z; use previous=true for the earlier instance]")
	s.Equal("50", api.queryOf(s.T(), podsListPath+"/web-c/log").Get("tailLines"))
}

func (s *logsMultiTestSuite) TestWorkloadSelectorKinds() {
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app"}, ready: true, log: "x\n"})
	routes["/api/v1/namespaces/default/services/web"] = stubResponse{Body: jsonBody(s.T(), map[string]any{
		"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "web"},
		"spec": map[string]any{"selector": map[string]any{"app": "web", "tier": "fe"}},
	})}
	text, isErr, api := s.call(Options{}, routes, map[string]any{"workload": "service/web"})
	s.False(isErr, text)
	s.Equal("app=web,tier=fe", api.queryOf(s.T(), podsListPath).Get("labelSelector"))

	routes["/apis/apps/v1/namespaces/default/deployments/expr"] = stubResponse{Body: jsonBody(s.T(), map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "expr"},
		"spec": map[string]any{"selector": map[string]any{"matchExpressions": []any{map[string]any{"key": "app", "operator": "In", "values": []any{"a", "b"}}}}},
	})}
	_, isErr, api = s.call(Options{}, routes, map[string]any{"workload": "deploy/expr"})
	s.False(isErr)
	s.Equal("app in (a,b)", api.queryOf(s.T(), podsListPath).Get("labelSelector"))
}

func (s *logsMultiTestSuite) TestWorkloadErrors() {
	routes := s.routes()
	dep := func(name string, spec map[string]any) {
		routes["/apis/apps/v1/namespaces/default/deployments/"+name] = stubResponse{Body: jsonBody(s.T(), map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": name}, "spec": spec})}
	}
	dep("none", map[string]any{})
	dep("empty", map[string]any{"selector": map[string]any{"matchLabels": map[string]any{}, "matchExpressions": []any{}}})
	dep("badexpr", map[string]any{"selector": map[string]any{"matchExpressions": []any{map[string]any{"key": "a", "operator": "Bogus"}}}})
	dep("shape", map[string]any{"selector": map[string]any{"matchLabels": "oops"}})
	dep("nonstring", map[string]any{"selector": map[string]any{"app": 3}})
	routes["/api/v1/namespaces/default/configmaps/cm"] = stubResponse{Body: jsonBody(s.T(), map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "cm"}})} // no spec at all: must not panic
	dep("ok", map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "x"}}})
	for name, want := range map[string]string{
		"deployment/none": "no spec.selector", "configmap/cm": "no spec.selector", "deployment/empty": "empty selector", "deployment/badexpr": "reading selector",
		"deployment/shape": "reading selector", "deployment/nonstring": "unsupported selector",
		"deployment/ok": `no pods match selector "app=x"`, "deployment/ghost": "ghost", "gadget/x": "unknown kind",
	} {
		text, isErr, _ := s.call(Options{}, routes, map[string]any{"workload": name})
		s.True(isErr, name)
		s.Contains(text, want, name)
	}
}

func (s *logsMultiTestSuite) TestWorkloadWithEmptySelectorObject() {
	routes := s.routes()
	routes["/apis/apps/v1/namespaces/default/deployments/all"] = stubResponse{Body: jsonBody(s.T(), map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "all"},
		"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"a": "b"}, "matchExpressions": []any{}}}})}
	text, isErr, _ := s.call(Options{}, routes, map[string]any{"workload": "deployment/all"})
	s.True(isErr)
	s.Contains(text, "no pods match")
}

func (s *logsMultiTestSuite) TestLabelSelectorModeAndMultiContainerNeedsChoice() {
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app", "sidecar"}, ready: true, log: "x\n"})
	text, isErr, api := s.call(Options{}, routes, map[string]any{"label_selector": "app=web"})
	s.True(isErr)
	s.Contains(text, "several containers")
	s.Equal("app=web", api.queryOf(s.T(), podsListPath).Get("labelSelector"))

	text, isErr, _ = s.call(Options{}, routes, map[string]any{"label_selector": "app=web", "container": "sidecar"})
	s.False(isErr, text)
	s.Contains(text, "==> web-1/sidecar <==")
	s.NotContains(text, "web-1/app")

	text, isErr, _ = s.call(Options{}, routes, map[string]any{"label_selector": "app=web", "all_containers": true})
	s.False(isErr, text)
	s.Contains(text, "web-1/app")
	s.Contains(text, "web-1/sidecar")

	_, isErr, _ = s.call(Options{}, routes, map[string]any{"label_selector": "app=web", "container": "nope"})
	s.True(isErr)
	_, isErr, _ = s.call(Options{}, s.routes(), map[string]any{"label_selector": "app=none"})
	s.True(isErr, "no pods match")
}

func (s *logsMultiTestSuite) TestSectionErrorsDoNotFailTheCall() {
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app", "sidecar"}, ready: true})
	routes[podsListPath+"/web-1/log"] = stubResponse{Status: 400, Body: statusBody(400, "BadRequest", "container is waiting to start")}
	text, isErr, _ := s.call(Options{}, routes, map[string]any{"pod": "web-1", "all_containers": true})
	s.False(isErr, text)
	s.Equal(2, strings.Count(text, "(error: "))
	s.Contains(text, "container is waiting to start")
}

func (s *logsMultiTestSuite) TestGrepKeepsNewestMatches() {
	log := "INFO a\nERROR one\nINFO b\nerror two\nERROR three\nINFO c\n"
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app"}, ready: true, log: log})
	text, isErr, api := s.call(Options{}, routes, map[string]any{"pod": "web-1", "grep": "ERROR", "tail_lines": 1})
	s.False(isErr, text)
	s.Equal("5000", api.queryOf(s.T(), podsListPath+"/web-1/log").Get("tailLines"), "grep scans the newest 5000 lines")
	s.Contains(text, "[grep: 2 of 6 scanned lines matched]")
	s.Contains(text, "ERROR three")
	s.NotContains(text, "ERROR one", "only the newest tail_lines matches are kept")

	text, _, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "grep": "error", "ignore_case": true})
	s.Contains(text, "[grep: 3 of 6")
	s.Contains(text, "error two")
	text, _, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "grep": "ERROR", "invert": true})
	s.Contains(text, "[grep: 4 of 6")
	s.NotContains(text, "ERROR one")
	s.Contains(text, "error two")
	text, _, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "grep": "nomatch"})
	s.Contains(text, "[grep: 0 of 6")
	s.Contains(text, "(no log output")

	text, isErr, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "grep": "("})
	s.True(isErr)
	s.Contains(text, "invalid grep expression")
}

func (s *logsMultiTestSuite) TestGrepInSections() {
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app", "sidecar"}, ready: true, log: "ok\nboom\n"})
	text, isErr, _ := s.call(Options{}, routes, map[string]any{"pod": "web-1", "all_containers": true, "grep": "boom"})
	s.False(isErr, text)
	s.Equal(2, strings.Count(text, "[grep: 1 of 2 scanned lines matched]"))
	s.NotContains(text, "ok\n")
}

func (s *logsMultiTestSuite) TestTimestampsAndSince() {
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app"}, ready: true, log: "2026-01-01T10:00:00Z hi\n"})
	_, isErr, api := s.call(Options{}, routes, map[string]any{"pod": "web-1", "timestamps": true, "since": "5m"})
	s.False(isErr)
	q := api.queryOf(s.T(), podsListPath+"/web-1/log")
	s.Equal("true", q.Get("timestamps"))
	s.Equal("300", q.Get("sinceSeconds"))
}

func (s *logsMultiTestSuite) TestRestartHintAndPrevious() {
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app"}, ready: true, restarts: 2, log: "boot\n"})
	text, _, _ := s.call(Options{}, routes, map[string]any{"pod": "web-1"})
	s.True(strings.HasPrefix(text[strings.Index(text, "\n")+1:], "[container restarted 2 times; last termination: OOMKilled exit=137"))
	s.Contains(text, "boot")
	text, _, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "previous": true})
	s.NotContains(text, "container restarted")
}

func (s *logsMultiTestSuite) TestPreviousWithoutRestartExplains() {
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app"}, ready: true})
	routes[podsListPath+"/web-1/log"] = stubResponse{Status: 400, Body: statusBody(400, "BadRequest", `previous terminated container "app" in pod "web-1" not found`)}
	text, isErr, _ := s.call(Options{}, routes, map[string]any{"pod": "web-1", "previous": true})
	s.True(isErr)
	s.Contains(text, `no previous instance of container "app" in pod "web-1": it has not restarted`)
	s.Contains(text, "previous terminated container not found")

	other := &APIError{Reason: "Forbidden", Message: "no"}
	s.Same(other, previousLogError(other, "app", LogRequest{Previous: true}))
	notPrev := &APIError{Reason: "BadRequest", Message: "previous terminated container x"}
	s.Same(notPrev, previousLogError(notPrev, "app", LogRequest{}), "only previous=true requests are rewritten")
	plain := fmt.Errorf("boom")
	s.Equal(plain, previousLogError(plain, "app", LogRequest{Previous: true}))
}

func (s *logsMultiTestSuite) TestEmptyOutputIsExplained() {
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app"}, ready: true, log: ""})
	text, isErr, _ := s.call(Options{}, routes, map[string]any{"pod": "web-1"})
	s.False(isErr)
	s.Contains(text, "(no log output in the newest 200 lines)")
	text, _, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "since": "2m"})
	s.Contains(text, "(no log output since=2m)")
	text, _, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "previous": true})
	s.Contains(text, "(no log output in the previous instance)")
}

func (s *logsMultiTestSuite) TestSectionBudgetTruncates() {
	long := strings.Repeat("0123456789abcdef\n", 400) // 6800 bytes
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app", "sidecar"}, ready: true, log: long})
	text, isErr, _ := s.call(Options{MaxLogBytes: 8192}, routes, map[string]any{"pod": "web-1", "all_containers": true})
	s.False(isErr, text)
	s.Equal(2, strings.Count(text, "[truncated: "))
}

func (s *logsMultiTestSuite) TestJSONFormatMultiSection() {
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app", "sidecar"}, ready: true, restarts: 1, log: "x\n"})
	text, isErr, _ := s.call(Options{}, routes, map[string]any{"pod": "web-1", "all_containers": true, "format": "json"})
	s.False(isErr)
	var env struct {
		Data logsData `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(text), &env))
	s.Require().Len(env.Data.Sections, 2)
	s.Equal("app", env.Data.Sections[0].Container)
	s.Equal(int32(1), env.Data.Sections[0].Restarts)
	s.Equal("x\n", env.Data.Sections[0].Text)
}

func (s *logsMultiTestSuite) TestValidation() {
	ok := logsArgs{Pod: "web"}
	s.NoError(validateLogsArgs(ok))
	s.NoError(validateLogsArgs(logsArgs{Workload: "deployment/web", MaxPods: 3, Grep: "a+", AllContainers: true}))
	s.NoError(validateLogsArgs(logsArgs{LabelSelector: "app=web"}))
	for name, a := range map[string]logsArgs{
		"none":             {},
		"two":              {Pod: "web", Workload: "deployment/web"},
		"three":            {Pod: "web", Workload: "deployment/web", LabelSelector: "a=b"},
		"bad workload":     {Workload: "web"},
		"empty kind":       {Workload: "/web"},
		"bad workload nm":  {Workload: "deployment/Web_1"},
		"bad selector":     {LabelSelector: "a==="},
		"bad pod":          {Pod: "Bad_Pod"},
		"bad namespace":    {Pod: "web", Namespace: "A_B"},
		"bad container":    {Pod: "web", Container: "A_B"},
		"all and one":      {Pod: "web", AllContainers: true, Container: "app"},
		"negative tail":    {Pod: "web", TailLines: -1},
		"negative pods":    {Pod: "web", MaxPods: -1},
		"too many pods":    {Pod: "web", MaxPods: maxLogPods + 1},
		"bad grep":         {Pod: "web", Grep: "("},
		"bad grep ignored": {Pod: "web", Grep: "[", IgnoreCase: true},
	} {
		s.Error(validateLogsArgs(a), name)
	}
}

func (s *logsMultiTestSuite) TestLogFilter() {
	re := regexp.MustCompile("a")
	kept, matched, scanned := logFilter("a1\nb\na2\r\nc\na3", re, false, 2)
	s.Equal("a2\r\na3", kept)
	s.Equal(3, matched)
	s.Equal(5, scanned)
	kept, matched, _ = logFilter("a1\nb\n", re, true, 0)
	s.Equal("b\n", kept)
	s.Equal(1, matched)
	kept, matched, scanned = logFilter("", re, false, 5)
	s.Empty(kept)
	s.Zero(matched + scanned)
}

func (s *logsMultiTestSuite) TestUnhealthyFirstAndRestartHistory() {
	pods := []corev1.Pod{
		{ObjectMeta: metav1.ObjectMeta{Name: "z-ok"}, Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Ready: true}}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "a-ok"}, Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Ready: true}}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "pending"}, Status: corev1.PodStatus{Phase: corev1.PodPending}},
		{ObjectMeta: metav1.ObjectMeta{Name: "flappy"}, Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Ready: true, RestartCount: 9}}}},
	}
	unhealthyFirst(pods)
	s.Equal([]string{"pending", "flappy", "a-ok", "z-ok"}, []string{pods[0].Name, pods[1].Name, pods[2].Name, pods[3].Name})

	pod := &corev1.Pod{Status: corev1.PodStatus{
		InitContainerStatuses:      []corev1.ContainerStatus{{Name: "init", RestartCount: 1}},
		EphemeralContainerStatuses: []corev1.ContainerStatus{{Name: "dbg", RestartCount: 2}},
		ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 3,
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 2}}}},
	}}
	n, last := restartHistory(pod, "app")
	s.Equal(int32(3), n)
	s.Contains(last, "Error exit=2")
	n, last = restartHistory(pod, "init")
	s.Equal(int32(1), n)
	s.Empty(last)
	n, _ = restartHistory(pod, "dbg")
	s.Equal(int32(2), n)
	n, last = restartHistory(pod, "ghost")
	s.Zero(n)
	s.Empty(last)
}

func (s *logsMultiTestSuite) TestRenderLogsVariants() {
	s.Equal("text", renderLogs(LogResult{Text: "text"}, false, false, "w"))
	s.Equal("(no log output w)", renderLogs(LogResult{}, false, false, "w"))
	out := renderLogs(LogResult{Text: "t", Restarts: 1}, false, false, "w")
	s.Equal("[container restarted 1 times; use previous=true for the earlier instance]\nt", out)
	out = renderLogs(LogResult{Text: "t", Truncated: true, OmittedBytes: 5}, false, false, "w")
	s.Equal("[truncated: 5 bytes of older log output omitted]\nt", out)
	out = renderLogs(LogResult{Text: "t", Truncated: true, OmittedBytes: 5}, false, true, "w")
	s.Equal("[grep scanned only the newest lines; 5 bytes of older output not scanned]\nt", out)
	out = renderLogs(LogResult{Text: "t"}, false, true, "w")
	s.Equal("t", out, "no marker when nothing was dropped")
}

func (s *logsMultiTestSuite) TestTruncateLines() {
	text := truncateLines("abcde\n", 4)
	s.Equal("abcd…[+1 B]\n", text)
	text = truncateLines("abcd\n", 4)
	s.Equal("abcd\n", text)
	text = truncateLines("ééé\r\n", 3)
	s.Equal("é…[+4 B]\r\n", text, "a multibyte rune on the boundary is not split")
	text = truncateLines("short\n"+strings.Repeat("x", 10)+"\nok\n"+strings.Repeat("y", 6), 5)
	s.Equal("short\nxxxxx…[+5 B]\nok\nyyyyy…[+1 B]", text)
	s.Equal(2, strings.Count(text, "…[+"), "only the long lines are marked")
	text = truncateLines("", 5)
	s.Empty(text)
}

func (s *logsMultiTestSuite) longLogRoutes() map[string]stubResponse {
	long := strings.Repeat("a", 1500) + "NEEDLE" + strings.Repeat("b", 494)
	return s.routes(fixturePod{name: "web-1", containers: []string{"app"}, ready: true, log: long + "\nshort\n"})
}

func (s *logsMultiTestSuite) TestMaxLineBytes() {
	routes := s.longLogRoutes()
	text, isErr, _ := s.call(Options{}, routes, map[string]any{"pod": "web-1"})
	s.False(isErr, text)
	s.Contains(text, strings.Repeat("a", 400)+"…[+1600 B]\nshort")
	s.NotContains(text, "NEEDLE")

	text, isErr, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "max_line_bytes": 5000})
	s.False(isErr, text)
	s.Contains(text, "NEEDLE")
	s.NotContains(text, "…[+")

	text, isErr, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "all_containers": true, "max_line_bytes": 10})
	s.False(isErr, text)
	s.Contains(text, "aaaaaaaaaa…[+1990 B]")

	text, isErr, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "max_line_bytes": -1})
	s.False(isErr, text)
	s.Contains(text, "NEEDLE")
	s.NotContains(text, "…[+")

	text, isErr, _ = s.call(Options{}, routes, map[string]any{"pod": "web-1", "max_line_bytes": -2})
	s.True(isErr)
	s.Contains(text, "InvalidArgument: argument \"max_line_bytes\" must be -1 or greater")
}

func (s *logsMultiTestSuite) TestLineLimit() {
	for _, c := range []struct{ max, containers, want int }{
		{0, 1, 400}, {0, 2, 240}, {0, 5, 240}, {-1, 3, -1}, {100, 3, 100}, {100, 1, 100},
	} {
		s.Equal(c.want, lineLimit(c.max, c.containers), "max=%d containers=%d", c.max, c.containers)
	}
}

func (s *logsMultiTestSuite) TestMultiContainerLineLimit() {
	line := strings.Repeat("j", 330)
	one := s.routes(fixturePod{name: "web-1", containers: []string{"app"}, ready: true, log: line + "\n"})
	text, isErr, _ := s.call(Options{}, one, map[string]any{"pod": "web-1"})
	s.False(isErr, text)
	s.Contains(text, line+"\n")
	s.NotContains(text, "…[+")

	text, isErr, _ = s.call(Options{}, one, map[string]any{"pod": "web-1", "all_containers": true})
	s.False(isErr, text)
	s.Contains(text, line, "all_containers on a one-container pod keeps 400")
	s.NotContains(text, "…[+")

	two := s.routes(
		fixturePod{name: "web-1", containers: []string{"app"}, ready: true, log: line + "\n"},
		fixturePod{name: "web-2", containers: []string{"app"}, ready: true, log: line + "\n"})
	two["/apis/apps/v1/namespaces/default/deployments/web"] = stubResponse{Body: jsonBody(s.T(), map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "web", "namespace": "default"},
		"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "web"}}},
	})}
	text, isErr, _ = s.call(Options{}, two, map[string]any{"workload": "deployment/web"})
	s.False(isErr, text)
	s.Equal(2, strings.Count(text, strings.Repeat("j", 240)+"…[+90 B]"))

	text, isErr, _ = s.call(Options{}, two, map[string]any{"workload": "deployment/web", "max_line_bytes": 400})
	s.False(isErr, text)
	s.NotContains(text, "…[+", "an explicit limit overrides the multi-container default")

	text, isErr, _ = s.call(Options{}, two, map[string]any{"workload": "deployment/web", "grep": strings.Repeat("j", 300)})
	s.False(isErr, text)
	s.Contains(text, "[grep: 1 of 1 scanned lines matched]")
	s.Contains(text, strings.Repeat("j", 240)+"…[+90 B]")
}

func (s *logsMultiTestSuite) TestInvalidSinceIsInvalidArgument() {
	text, isErr, _ := s.call(Options{}, s.longLogRoutes(), map[string]any{"pod": "web-1", "since": "yesterday"})
	s.True(isErr)
	s.Contains(text, "InvalidArgument: invalid since")
}

func (s *logsMultiTestSuite) TestTruncateLinesNoLimit() {
	text := strings.Repeat("a", 900) + "\nb\n"
	s.Equal(text, truncateLines(text, noLineLimit))
	s.Contains(truncateLines(text, 10), "…[+890 B]")
}

func (s *logsMultiTestSuite) TestMaxLineBytesSchema() {
	prop := logsTool().InputSchema.(map[string]any)["properties"].(map[string]any)["max_line_bytes"].(map[string]any)
	s.Equal(noLineLimit, prop["minimum"])
	s.Contains(prop["description"], "-1")
	s.Contains(logsTool().Description, "-1")
	s.Contains(prop["description"], "400")
	s.Contains(prop["description"], "240")
	s.Contains(logsTool().Description, "240")
}

func (s *logsMultiTestSuite) TestGrepMatchesFullLineThenTruncates() {
	text, isErr, _ := s.call(Options{}, s.longLogRoutes(), map[string]any{"pod": "web-1", "grep": "NEEDLE"})
	s.False(isErr, text)
	s.Contains(text, "[grep: 1 of 2 scanned lines matched]")
	s.Contains(text, strings.Repeat("a", 400)+"…[+1600 B]")
	s.NotContains(text, "short")
}

func (s *logsMultiTestSuite) TestGrepTruncationMarker() {
	log := strings.Repeat("filler line of text\nERROR x\n", 60)
	routes := s.routes(fixturePod{name: "web-1", containers: []string{"app"}, ready: true, log: log})
	text, isErr, _ := s.call(Options{MaxLogBytes: 200}, routes, map[string]any{"pod": "web-1"})
	s.False(isErr, text)
	s.Contains(text, "[truncated: ")
	text, isErr, _ = s.call(Options{MaxLogBytes: 200}, routes, map[string]any{"pod": "web-1", "grep": "ERROR", "all_containers": true})
	s.False(isErr, text)
	s.NotContains(text, "[truncated: ")
	s.Contains(text, "[grep scanned only the newest lines; ")
}

func (s *logsMultiTestSuite) TestMissingPodNamesNamespace() {
	routes := s.routes()
	routes[podsListPath+"/ghost"] = stubResponse{Status: 404, Body: statusBody(404, "NotFound", `pods "ghost" not found`)}
	text, isErr, _ := s.call(Options{}, routes, map[string]any{"pod": "ghost"})
	s.True(isErr)
	s.Contains(text, `pods "ghost" not found in namespace "default"`)
	s.Equal(1, strings.Count(text, `namespace "default"`))
}
