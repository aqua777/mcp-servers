package k8s

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"
)

type describeSuite struct{ suite.Suite }

func TestDescribe(t *testing.T) { suite.Run(t, new(describeSuite)) }

var describeBase = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// podFixture is pod web-1 in prod, owned by ReplicaSet web-abc, with one init
// container and one running container restarted twice.
func podFixture() *unstructured.Unstructured {
	pod := unstructuredObject("v1", "Pod", "prod", "web-1", map[string]any{
		"spec": map[string]any{"containers": []any{map[string]any{"name": "app"}}},
		"status": map[string]any{
			"initContainerStatuses": []any{map[string]any{
				"name": "init", "ready": true, "restartCount": int64(0), "image": "busybox",
				"state": map[string]any{"terminated": map[string]any{"exitCode": int64(0)}}, "containerID": "id-init",
			}},
			"containerStatuses": []any{map[string]any{
				"name": "app", "ready": true, "restartCount": int64(2), "image": "nginx:1.27",
				"state":     map[string]any{"running": map[string]any{"startedAt": "t"}},
				"lastState": map[string]any{"terminated": map[string]any{"exitCode": int64(1)}}, "containerID": "id-app",
			}},
		},
	})
	pod.SetUID("uid-web-1")
	_ = unstructured.SetNestedSlice(pod.Object, []any{map[string]any{
		"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": "web-abc", "uid": "rs-uid", "controller": true,
	}}, "metadata", "ownerReferences")
	return pod
}

func (s *describeSuite) cluster(events []corev1.Event, objs ...runtime.Object) *fakeCluster {
	c := newGetCluster(summaryTables(objs...), objs...)
	c.core = eventsClient(events, nil)
	return c
}

// summaryTables serves the Table of the first object in its namespace: the
// Deployment table for Deployments, a generic one otherwise.
func summaryTables(objs ...runtime.Object) *fakeTableClient {
	if len(objs) == 0 {
		return &fakeTableClient{}
	}
	obj := objs[0].(*unstructured.Unstructured)
	table := genericTable(obj.GetName())
	if obj.GetKind() == "Deployment" {
		table = deploymentTable(obj.GetName())
	}
	return tableClient(obj.GetNamespace(), table)
}

// genericTable is a one-row Table with the columns Name, Status and Age.
func genericTable(name string) *metav1.Table {
	return oneRowTable([]metav1.TableColumnDefinition{{Name: "Name"}, {Name: "Status"}, {Name: "Age"}}, name, "Running", "3d")
}

func (s *describeSuite) describe(c Cluster, in DescribeInput) (map[string]any, error) {
	res, err := s.call(c, in)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	s.Require().NoError(yaml.Unmarshal([]byte(resultText(s.T(), res, 0)), &doc))
	return doc, nil
}

func (s *describeSuite) call(c Cluster, in DescribeInput) (*mcp.CallToolResult, error) {
	res, _, err := (&server{cluster: c}).handleDescribe(context.Background(), nil, in)
	return res, err
}

// summaryOrder returns the single keys of the summary list in list order.
func summaryOrder(doc map[string]any) []string {
	var out []string
	for _, e := range doc["summary"].([]any) {
		for k := range e.(map[string]any) {
			out = append(out, k)
		}
	}
	return out
}

func standardDeployment() DescribeInput {
	return DescribeInput{Verbosity: "standard", Resource: "deployments", Name: "stargate-dev", Namespace: "prod"}
}

func (s *describeSuite) podEvents() []corev1.Event {
	return []corev1.Event{
		event("prod", "e1", "Pod", "web-1", "uid-web-1", describeBase.Add(2*time.Minute)),
		event("prod", "e2", "Pod", "web-1", "uid-web-1", describeBase),
		event("prod", "other-kind", "Deployment", "web-1", "uid-web-1", describeBase),
		event("prod", "other-name", "Pod", "web-2", "uid-web-2", describeBase),
		event("dev", "other-ns", "Pod", "web-1", "uid-web-1", describeBase),
	}
}

func (s *describeSuite) TestMinimalOnlyObjectAndOwners() {
	doc, err := s.describe(s.cluster(s.podEvents(), podFixture()), DescribeInput{Verbosity: "minimal", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	s.ElementsMatch([]string{"object", "ownerReferences"}, keysOf(doc))
	s.Equal("Pod", doc["object"].(map[string]any)["kind"])
	owners := doc["ownerReferences"].([]any)
	s.Equal("web-abc", owners[0].(map[string]any)["name"])
}

func (s *describeSuite) TestStandardStatusesAndEvents() {
	doc, err := s.describe(s.cluster(s.podEvents(), podFixture()), DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	statuses := doc["containerStatuses"].([]any)
	s.Require().Len(statuses, 2)
	s.Equal("init", statuses[0].(map[string]any)["name"])
	app := statuses[1].(map[string]any)
	s.Equal("nginx:1.27", app["image"])
	s.EqualValues(2, app["restartCount"])
	s.Contains(app, "lastState")
	s.NotContains(app, "containerID")

	events := doc["events"].([]any)
	s.Require().Len(events, 2, "only events of this Pod")
	s.Equal("BackOff", events[0].(map[string]any)["reason"])
	s.Equal("msg e2", events[0].(map[string]any)["message"], "oldest first")
	s.Equal("msg e1", events[1].(map[string]any)["message"])
	s.Equal(describeBase.Format(time.RFC3339), events[0].(map[string]any)["lastTimestamp"])

	s.Equal([]string{"Status", "Age"}, summaryOrder(doc))

	status := doc["object"].(map[string]any)["status"]
	s.NotContains(status, "containerStatuses")
	s.NotContains(status, "initContainerStatuses")
}

func (s *describeSuite) TestFullEmbedsCompleteEntries() {
	doc, err := s.describe(s.cluster(s.podEvents(), podFixture()), DescribeInput{Verbosity: "full", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	s.Equal("id-app", doc["containerStatuses"].([]any)[1].(map[string]any)["containerID"])
	ev := doc["events"].([]any)[0].(map[string]any)
	s.Equal("Event", ev["kind"])
	s.Equal("e2", ev["metadata"].(map[string]any)["name"])
}

func (s *describeSuite) TestNonPodHasNoStatusesAndNoOwners() {
	dep := unstructuredObject("apps/v1", "Deployment", "prod", "web", nil)
	doc, err := s.describe(s.cluster(nil, dep), DescribeInput{Verbosity: "standard", Resource: "deployments", Name: "web", Namespace: "prod"})
	s.Require().NoError(err)
	s.NotContains(doc, "containerStatuses")
	s.NotContains(doc, "ownerReferences")
	s.Equal([]any{}, doc["events"], "zero events render as an empty list")
}

func (s *describeSuite) TestPodWithoutStatusesHasEmptyList() {
	doc, err := s.describe(s.cluster(nil, unstructuredObject("v1", "Pod", "prod", "bare", nil)), DescribeInput{Verbosity: "standard", Resource: "pods", Name: "bare", Namespace: "prod"})
	s.Require().NoError(err)
	s.Equal([]any{}, doc["containerStatuses"])
}

func (s *describeSuite) TestClusterScopedReadsDefaultNamespaceEvents() {
	var listed []string
	c := newGetCluster(tableClient("", genericTable("n1")), unstructuredObject("v1", "Node", "", "n1", nil))
	c.core = eventsClient([]corev1.Event{{
		ObjectMeta:     event("default", "ne", "", "", "", describeBase).ObjectMeta,
		InvolvedObject: corev1.ObjectReference{Kind: "Node", Name: "n1"},
		Message:        "node event",
	}}, &listed)
	doc, err := s.describe(c, DescribeInput{Verbosity: "standard", Resource: "nodes", Name: "n1"})
	s.Require().NoError(err)
	s.Equal([]string{"default"}, listed)
	s.Require().Len(doc["events"], 1)
	s.Equal("node event", doc["events"].([]any)[0].(map[string]any)["message"])
}

func (s *describeSuite) TestEventsCappedKeepingNewest() {
	var events []corev1.Event
	for i := 0; i < MaxDescribeEvents+5; i++ {
		events = append(events, event("prod", fmt.Sprintf("e%03d", i), "Pod", "web-1", "uid-web-1", describeBase.Add(time.Duration(i)*time.Second)))
	}
	// Newest first, so the cap only keeps the newest events if they are sorted.
	slices.Reverse(events)
	doc, err := s.describe(s.cluster(events, podFixture()), DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	got := doc["events"].([]any)
	s.Require().Len(got, MaxDescribeEvents)
	s.Equal("msg e005", got[0].(map[string]any)["message"])
	s.Equal(fmt.Sprintf("msg e%03d", MaxDescribeEvents+4), got[len(got)-1].(map[string]any)["message"])
}

func (s *describeSuite) TestEventsListErrorReturned() {
	c := newGetCluster(tableClient("prod", genericTable("web-1")), podFixture())
	boom := errors.New("boom")
	c.core = failingEventsClient(boom)
	_, err := s.describe(c, DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.ErrorIs(err, boom)
}

func (s *describeSuite) TestSecretRedactedAtAllVerbosities() {
	secret := unstructuredObject("v1", "Secret", "prod", "db", map[string]any{
		"data": map[string]any{"pw": secretPayload},
		"metadata": map[string]any{"name": "db", "namespace": "prod", "annotations": map[string]any{
			lastAppliedAnnotation: secretPayload,
		}},
	})
	for _, v := range []string{"minimal", "standard", "full"} {
		res, _, err := (&server{cluster: s.cluster(nil, secret)}).handleDescribe(context.Background(), nil,
			DescribeInput{Verbosity: v, Resource: "secrets", Name: "db", Namespace: "prod"})
		s.Require().NoError(err, v)
		s.NotContains(resultText(s.T(), res, 0), secretPayload, v)
	}
}

func (s *describeSuite) TestErrors() {
	c := s.cluster(nil, podFixture())
	_, err := s.describe(c, DescribeInput{Verbosity: "loud", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.ErrorIs(err, ErrInvalidVerbosity)
	_, err = s.describe(c, DescribeInput{Verbosity: "standard", Resource: "pods", Namespace: "prod"})
	s.ErrorIs(err, ErrInvalidArgument)
	_, err = s.describe(c, DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1"})
	s.ErrorIs(err, ErrScope)
	_, err = s.describe(c, DescribeInput{Verbosity: "standard", Resource: "nope", Name: "x", Namespace: "prod"})
	s.ErrorIs(err, ErrUnknownResource)
	_, err = s.describe(c, DescribeInput{Verbosity: "standard", Resource: "pods", Name: "missing", Namespace: "prod"})
	s.True(apierrors.IsNotFound(err), "%v", err)
	s.Empty(c.tables.(*fakeTableClient).calls, "no Table request before the object is found")
}

func (s *describeSuite) TestDescribeObjectRejectsObjectWithoutKind() {
	_, err := describeObject(&unstructured.Unstructured{Object: map[string]any{}}, VerbosityStandard)
	s.Error(err)
}

func (s *describeSuite) TestEventTimeFallbacks() {
	e := event("prod", "e", "Pod", "p", "", describeBase)
	s.Equal(describeBase, eventTime(&e))
	e.LastTimestamp = metav1.Time{}
	e.EventTime.Time = describeBase.Add(time.Hour)
	s.Equal(describeBase.Add(time.Hour), eventTime(&e))
	e.EventTime.Time = time.Time{}
	e.CreationTimestamp.Time = describeBase.Add(2 * time.Hour)
	s.Equal(describeBase.Add(2*time.Hour), eventTime(&e))
	entry, err := eventEntry(e, VerbosityStandard)
	s.Require().NoError(err)
	s.NotContains(entry, "lastTimestamp")
}

func (s *describeSuite) TestEventFieldSelectorOmitsEmptyNamespaceAndUID() {
	s.ElementsMatch([]string{"involvedObject.kind=Node", "involvedObject.name=n1"},
		strings.Split(eventFieldSelector(unstructuredObject("v1", "Node", "", "n1", nil)), ","))
	s.Contains(eventFieldSelector(podFixture()), "involvedObject.uid=uid-web-1")
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func (s *describeSuite) TestMalformedStatusEntriesSkipped() {
	pod := podFixture()
	s.Require().NoError(unstructured.SetNestedSlice(pod.Object, []any{"not-a-map", map[string]any{"name": "app"}}, "status", "containerStatuses"))
	statuses := containerStatuses(pod, VerbosityStandard)
	s.Require().Len(statuses, 2) // the init container and app
	s.Equal("app", statuses[1].(map[string]any)["name"])
}

func (s *describeSuite) TestSummaryFollowsServerColumnOrder() {
	c := s.cluster(nil, deployment7Fixture())
	doc, err := s.describe(c, standardDeployment())
	s.Require().NoError(err)
	s.Equal([]string{"Ready", "Up-to-date", "Available", "Age", "Containers", "Images", "Selector"}, summaryOrder(doc))
	first := doc["summary"].([]any)[0].(map[string]any)
	s.Equal("3/3", first["Ready"])
	s.Equal("3", doc["summary"].([]any)[1].(map[string]any)["Up-to-date"])
	s.Contains(doc, "object")
	s.Contains(doc, "events")

	calls := c.tables.(*fakeTableClient).calls
	s.Require().Len(calls, 1)
	s.Equal("prod", calls[0].namespace)
	s.Equal("metadata.name=stargate-dev", calls[0].opts.FieldSelector)
	s.Equal("deployments", calls[0].gvr.Resource)
}

func (s *describeSuite) TestSummaryOfCRDLikeTableHasAgeOnly() {
	table := oneRowTable([]metav1.TableColumnDefinition{{Name: "Name"}, {Name: "Age"}}, "stargate-dev", "5d")
	c := newGetCluster(tableClient("prod", table), deployment7Fixture())
	c.core = eventsClient(nil, nil)
	res, err := s.call(c, standardDeployment())
	s.Require().NoError(err)
	s.Len(res.Content, 1)
	var doc map[string]any
	s.Require().NoError(yaml.Unmarshal([]byte(resultText(s.T(), res, 0)), &doc))
	s.Equal([]string{"Age"}, summaryOrder(doc))
}

func (s *describeSuite) TestNameOnlyTableOmitsSummaryWithoutWarning() {
	table := oneRowTable([]metav1.TableColumnDefinition{{Name: "Name"}}, "stargate-dev")
	c := newGetCluster(tableClient("prod", table), deployment7Fixture())
	c.core = eventsClient(nil, nil)
	res, err := s.call(c, standardDeployment())
	s.Require().NoError(err)
	s.Len(res.Content, 1)
	s.NotContains(resultText(s.T(), res, 0), "summary:")
}

func (s *describeSuite) TestUnusableTableDegradesToWarning() {
	twoRows := deploymentTable("stargate-dev")
	twoRows.Rows = append(twoRows.Rows, twoRows.Rows[0])
	short := deploymentTable("stargate-dev")
	short.Rows[0].Cells = short.Rows[0].Cells[:3]
	forbidden := apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, "", errors.New("no list"))
	cases := map[string]*fakeTableClient{
		"unsupported": {err: ErrTableUnsupported},
		"forbidden":   {err: forbidden},
		"zero rows":   tableClient("prod", &metav1.Table{ColumnDefinitions: deploymentTable("x").ColumnDefinitions}),
		"two rows":    tableClient("prod", twoRows),
		"short row":   tableClient("prod", short),
		"other name":  tableClient("prod", deploymentTable("another")),
	}
	for name, tables := range cases {
		c := s.cluster(nil, deployment7Fixture())
		c.tables = tables
		res, err := s.call(c, standardDeployment())
		s.Require().NoError(err, name)
		s.Require().Len(res.Content, 2, name)
		s.True(strings.HasPrefix(resultText(s.T(), res, 1), "# warning: summary unavailable: "), "%s: %s", name, resultText(s.T(), res, 1))
		body := resultText(s.T(), res, 0)
		s.NotContains(body, "summary:", name)
		s.Contains(body, "object:", name)
		s.Contains(body, "events:", name)
	}
}

func (s *describeSuite) TestUnusablePodTableKeepsContainerStatuses() {
	c := s.cluster(s.podEvents(), podFixture())
	c.tables = &fakeTableClient{err: ErrTableUnsupported}
	res, err := s.call(c, DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	s.Require().Len(res.Content, 2)
	s.Contains(resultText(s.T(), res, 0), "containerStatuses:")
	s.Contains(resultText(s.T(), res, 1), ErrTableUnsupported.Error())
}

func (s *describeSuite) TestContextErrorFailsCall() {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		c := s.cluster(nil, deployment7Fixture())
		c.tables = &fakeTableClient{err: cause}
		_, err := s.describe(c, standardDeployment())
		s.ErrorIs(err, cause)
		s.NotErrorIs(err, ErrSummaryUnavailable)
	}
}

func (s *describeSuite) TestMinimalAndFullMakeNoTableRequestAndMatchGolden() {
	cases := []struct {
		file string
		in   DescribeInput
		c    func() *fakeCluster
	}{
		{"deployment", DescribeInput{Resource: "deployments", Name: "stargate-dev", Namespace: "prod"}, func() *fakeCluster { return s.cluster(nil, deployment7Fixture()) }},
		{"pod", DescribeInput{Resource: "pods", Name: "web-1", Namespace: "prod"}, func() *fakeCluster { return s.cluster(s.podEvents(), podFixture()) }},
	}
	for _, tc := range cases {
		for _, v := range []string{"minimal", "full"} {
			c := tc.c()
			in := tc.in
			in.Verbosity = v
			res, err := s.call(c, in)
			s.Require().NoError(err)
			s.Len(res.Content, 1)
			s.Empty(c.tables.(*fakeTableClient).calls, "%s %s", tc.file, v)
			want, err := os.ReadFile("testdata/describe_" + tc.file + "_" + v + ".golden")
			s.Require().NoError(err)
			s.Equal(string(want), resultText(s.T(), res, 0), "%s %s", tc.file, v)
		}
	}
}

func (s *describeSuite) TestDescribeSummaryRequestsClusterScopedNamespace() {
	tables := tableClient("", genericTable("n1"))
	res := Resource{GVR: schema.GroupVersionResource{Version: "v1", Resource: "nodes"}}
	summary, err := describeSummary(context.Background(), tables, res, "", "n1")
	s.Require().NoError(err)
	s.Len(summary, 2)
	s.Require().Len(tables.calls, 1)
	s.Equal("", tables.calls[0].namespace)
	s.Equal("metadata.name=n1", tables.calls[0].opts.FieldSelector)
	s.Empty(tables.calls[0].opts.LabelSelector)
	s.Zero(tables.calls[0].opts.Limit)
}

func (s *describeSuite) TestDescribeSummaryErrors() {
	res := Resource{GVR: schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}}
	_, err := describeSummary(context.Background(), &fakeTableClient{err: ErrTableUnsupported}, res, "prod", "web")
	s.ErrorIs(err, ErrSummaryUnavailable)
	s.ErrorIs(err, ErrTableUnsupported)

	noName := oneRowTable([]metav1.TableColumnDefinition{{Name: "Age"}}, "ignored")
	noName.Rows[0].Cells = []any{"3d"}
	summary, err := describeSummary(context.Background(), tableClient("prod", noName), res, "prod", "web")
	s.Require().NoError(err, "a Table without Name column cannot be checked")
	s.Len(summary, 1)

	_, err = describeSummary(context.Background(), tableClient("prod", genericTable("other")), res, "prod", "web")
	s.ErrorIs(err, ErrSummaryUnavailable)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tables := tableClient("prod", genericTable("web"))
	_, err = describeSummary(ctx, tables, res, "prod", "web")
	s.ErrorIs(err, context.Canceled)
	s.NotErrorIs(err, ErrSummaryUnavailable)
	s.Empty(tables.calls)
}

func (s *describeSuite) TestStandardDeploymentIsTrimmedAndFullIsComplete() {
	std, err := s.call(s.cluster(nil, deployment7Fixture()), standardDeployment())
	s.Require().NoError(err)
	out := resultText(s.T(), std, 0)
	s.Less(strings.Count(out, "\n"), 80)
	for _, want := range []string{
		"replicas:", "type: RollingUpdate", "availableReplicas:", "type: Available", "type: Progressing",
		"<7 items>", "<8 items>", "- Containers:", "- Images:", "- Selector:",
	} {
		s.Contains(out, want)
	}
	s.NotContains(out, "annotations")

	in := standardDeployment()
	in.Verbosity = "full"
	full, err := s.call(s.cluster(nil, deployment7Fixture()), in)
	s.Require().NoError(err)
	want, err := os.ReadFile("testdata/describe_deployment_full.golden")
	s.Require().NoError(err)
	s.Equal(string(want), resultText(s.T(), full, 0))
}

func (s *describeSuite) TestStandardPodIsShorterThanPreSprintRendering() {
	in := DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1", Namespace: "prod"}
	doc, err := s.describe(s.cluster(s.podEvents(), podFixture()), in)
	s.Require().NoError(err)
	got, err := FormatValue(doc)
	s.Require().NoError(err)

	// The pre-sprint document differs only in its object: the untrimmed
	// ShapeObject rendering, which keeps the Pod's status entries.
	doc["object"], err = ShapeObject(podFixture(), VerbosityStandard)
	s.Require().NoError(err)
	old, err := FormatValue(doc)
	s.Require().NoError(err)
	s.Less(strings.Count(got, "\n"), strings.Count(old, "\n"))
}

func (s *describeSuite) TestStandardSecretTrimmedAndRedacted() {
	secret := unstructuredObject("v1", "Secret", "prod", "db", map[string]any{
		"data":       map[string]any{"pw": secretPayload},
		"stringData": map[string]any{"user": secretPayload},
		"metadata": map[string]any{"name": "db", "namespace": "prod", "annotations": map[string]any{
			lastAppliedAnnotation: secretPayload,
		}},
	})
	doc, err := s.describe(s.cluster(nil, secret), DescribeInput{Verbosity: "standard", Resource: "secrets", Name: "db", Namespace: "prod"})
	s.Require().NoError(err)
	object := doc["object"].(map[string]any)
	s.Equal(map[string]any{"pw": RedactedValue}, object["data"])
	s.Equal(map[string]any{"user": RedactedValue}, object["stringData"])
	s.NotContains(object["metadata"], "annotations")
}
