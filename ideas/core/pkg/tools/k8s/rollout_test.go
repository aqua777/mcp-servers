package k8s

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type rolloutTestSuite struct {
	suite.Suite
}

func TestRolloutTestSuite(t *testing.T) {
	suite.Run(t, new(rolloutTestSuite))
}

// workload builds a workload object from JSON fragments for metadata extras,
// spec and status.
func (s *rolloutTestSuite) workload(kind, spec, status string) *unstructured.Unstructured {
	doc := `{"apiVersion":"apps/v1","kind":"` + kind + `","metadata":{"name":"web","namespace":"default","generation":2},` +
		`"spec":` + spec + `,"status":` + status + `}`
	obj := &unstructured.Unstructured{}
	s.Require().NoError(obj.UnmarshalJSON([]byte(doc)))
	return obj
}

const deadlineCondition = `[{"type":"Progressing","status":"False","reason":"ProgressDeadlineExceeded","message":"ReplicaSet web-2 has timed out progressing."}]`

func (s *rolloutTestSuite) TestRolloutVerdict() {
	cases := []struct {
		name, kind, spec, status string
		verdict, reason          string
		counts                   [4]int64
	}{
		{"deployment complete", "Deployment", `{"replicas":3}`,
			`{"observedGeneration":2,"replicas":3,"updatedReplicas":3,"readyReplicas":3,"availableReplicas":3}`,
			verdictComplete, "", [4]int64{3, 3, 3, 3}},
		{"deployment progressing", "Deployment", `{"replicas":3}`,
			`{"observedGeneration":2,"replicas":4,"updatedReplicas":1,"readyReplicas":3,"availableReplicas":3}`,
			verdictInProgress, "", [4]int64{3, 1, 3, 3}},
		{"deployment old replicas still terminating", "Deployment", `{"replicas":3}`,
			`{"observedGeneration":2,"replicas":4,"updatedReplicas":3,"readyReplicas":3,"availableReplicas":3}`,
			verdictInProgress, "", [4]int64{3, 3, 3, 3}},
		{"deployment generation not observed", "Deployment", `{"replicas":1}`,
			`{"observedGeneration":1,"replicas":1,"updatedReplicas":1,"readyReplicas":1,"availableReplicas":1}`,
			verdictInProgress, "", [4]int64{1, 1, 1, 1}},
		{"deployment stalled", "Deployment", `{"replicas":3}`,
			`{"observedGeneration":2,"replicas":4,"updatedReplicas":1,"readyReplicas":3,"availableReplicas":3,"conditions":` + deadlineCondition + `}`,
			verdictStalled, reasonDeadlineExceeded, [4]int64{3, 1, 3, 3}},
		{"deployment paused", "Deployment", `{"replicas":2,"paused":true}`,
			`{"observedGeneration":2,"replicas":2,"updatedReplicas":2,"readyReplicas":2,"availableReplicas":2}`,
			verdictStalled, reasonPaused, [4]int64{2, 2, 2, 2}},
		{"deployment default replicas", "Deployment", `{}`,
			`{"observedGeneration":2,"replicas":1,"updatedReplicas":1,"readyReplicas":1}`,
			verdictComplete, "", [4]int64{1, 1, 1, 1}},
		{"statefulset complete", "StatefulSet", `{"replicas":2}`,
			`{"observedGeneration":2,"replicas":2,"updatedReplicas":2,"readyReplicas":2,"currentRevision":"r2","updateRevision":"r2"}`,
			verdictComplete, "", [4]int64{2, 2, 2, 2}},
		{"statefulset mid-update", "StatefulSet", `{"replicas":2}`,
			`{"observedGeneration":2,"replicas":2,"updatedReplicas":1,"readyReplicas":2,"currentRevision":"r1","updateRevision":"r2"}`,
			verdictInProgress, "", [4]int64{2, 1, 2, 2}},
		{"statefulset revisions differ", "StatefulSet", `{"replicas":1}`,
			`{"observedGeneration":2,"replicas":1,"updatedReplicas":1,"readyReplicas":1,"currentRevision":"r1","updateRevision":"r2"}`,
			verdictInProgress, "", [4]int64{1, 1, 1, 1}},
		{"daemonset complete", "DaemonSet", `{}`,
			`{"observedGeneration":2,"desiredNumberScheduled":3,"updatedNumberScheduled":3,"numberReady":3,"numberAvailable":3}`,
			verdictComplete, "", [4]int64{3, 3, 3, 3}},
		{"daemonset mid-update", "DaemonSet", `{}`,
			`{"observedGeneration":2,"desiredNumberScheduled":3,"updatedNumberScheduled":2,"numberReady":3,"numberAvailable":3}`,
			verdictInProgress, "", [4]int64{3, 2, 3, 3}},
	}
	for _, tc := range cases {
		st, err := rolloutVerdict(s.workload(tc.kind, tc.spec, tc.status))
		s.Require().NoError(err, tc.name)
		s.Equal(tc.verdict, st.Verdict, tc.name)
		s.Equal(tc.reason, st.Reason, tc.name)
		s.Equal(tc.counts, [4]int64{st.Desired, st.Updated, st.Ready, st.Available}, tc.name)
		s.Equal(tc.kind, st.Kind)
		s.Equal("web", st.Name)
	}
}

func (s *rolloutTestSuite) TestConditionsAreCopied() {
	st, err := rolloutVerdict(s.workload("Deployment", `{"replicas":1}`,
		`{"observedGeneration":2,"conditions":[{"type":"Available","status":"True","reason":"MinimumReplicasAvailable","message":"ok"},"junk"]}`))
	s.Require().NoError(err)
	s.Equal([]RolloutCondition{{Type: "Available", Status: "True", Reason: "MinimumReplicasAvailable", Message: "ok"}}, st.Conditions)
}

func (s *rolloutTestSuite) TestUnsupportedKind() {
	obj := &unstructured.Unstructured{Object: map[string]any{"kind": "Pod"}}
	_, err := rolloutVerdict(obj)
	s.ErrorContains(err, "Deployment, StatefulSet and DaemonSet")
}

const deploymentPath = "/apis/apps/v1/namespaces/default/deployments/web"

func (s *rolloutTestSuite) TestHandlerReportsStalledRollout() {
	deploy := s.workload("Deployment", `{"replicas":3}`,
		`{"observedGeneration":2,"replicas":4,"updatedReplicas":1,"readyReplicas":3,"availableReplicas":3,"conditions":`+deadlineCondition+`}`)
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{deploymentPath: {Body: jsonBody(s.T(), deploy.Object)}})
	res := callTool(s.T(), cs, ToolRolloutStatus, map[string]any{"kind": "deploy", "name": "web"})
	text := resultText(res)
	s.False(res.IsError, text)
	s.Contains(text, "Deployment/web: stalled (ProgressDeadlineExceeded)")
	s.Contains(text, "desired: 3  updated: 1  ready: 3  available: 3")
	s.Contains(text, "ReplicaSet web-2 has timed out progressing.")

	res = callTool(s.T(), cs, ToolRolloutStatus, map[string]any{"kind": "deploy", "name": "web", "format": "json"})
	var env struct {
		Data RolloutStatus `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &env))
	s.Equal(verdictStalled, env.Data.Verdict)
	s.Equal(reasonDeadlineExceeded, env.Data.Reason)
}

func (s *rolloutTestSuite) TestHandlerRejectsPodKindWithoutFetching() {
	cs, api := serveTools(s.T(), Options{}, nil)
	res := callTool(s.T(), cs, ToolRolloutStatus, map[string]any{"kind": "pod", "name": "web-1"})
	s.True(res.IsError)
	s.Contains(resultText(res), "Deployment, StatefulSet and DaemonSet")
	s.Empty(api.requestsTo("/api/v1/namespaces/default/pods/web-1"))
	s.Empty(api.requestsTo("/apis/apps/v1/namespaces/default/deployments/web-1"))
}

func (s *rolloutTestSuite) TestHandlerErrorsAndScope() {
	cs, api := serveTools(s.T(), Options{AllowedNamespaces: []string{"a"}}, map[string]stubResponse{
		"/apis/apps/v1/namespaces/a/deployments/web": {Status: 404, Body: statusBody(404, "NotFound", "gone")},
	})
	res := callTool(s.T(), cs, ToolRolloutStatus, map[string]any{"kind": "deploy", "name": "web", "namespace": "b"})
	s.True(res.IsError)
	s.Contains(resultText(res), "not allowed")
	s.Empty(api.requestsTo("/apis/apps/v1/namespaces/b/deployments/web"))
	res = callTool(s.T(), cs, ToolRolloutStatus, map[string]any{"kind": "deploy", "name": "web", "namespace": "a"})
	s.True(res.IsError)
	s.Contains(resultText(res), "NotFound")
	s.True(callTool(s.T(), cs, ToolRolloutStatus, map[string]any{"kind": "deploy"}).IsError)
}

func (s *rolloutTestSuite) TestHandlerReportsKindMismatchFromServer() {
	// The server returns a Pod body for a Deployment request; rolloutVerdict rejects it.
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/apis/apps/v1/namespaces/default/deployments/web": {Body: jsonBody(s.T(), objDoc("Pod", "web", "p1", ""))},
	})
	res := callTool(s.T(), cs, ToolRolloutStatus, map[string]any{"kind": "deploy", "name": "web"})
	s.True(res.IsError)
	s.Contains(resultText(res), "Deployment, StatefulSet and DaemonSet")
}
