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
	init := statuses[0].(map[string]any)
	s.Equal("init", init["name"])
	s.Equal("init", init["type"])
	s.Equal("terminated exitCode=0", init["state"])
	app := statuses[1].(map[string]any)
	s.Equal("nginx:1.27", app["image"])
	s.EqualValues(2, app["restartCount"])
	s.Equal("terminated exitCode=1", app["lastState"])
	s.NotContains(app, "containerID")
	s.NotContains(app, "type")

	events := doc["events"].([]any)
	s.Require().Len(events, 2, "only events of this Pod")
	s.Equal("BackOff", events[0].(map[string]any)["reason"])
	s.Equal("msg e2", events[0].(map[string]any)["message"], "oldest first")
	s.Equal("msg e1", events[1].(map[string]any)["message"])
	s.Equal(describeBase.Format(time.RFC3339), events[0].(map[string]any)["lastTimestamp"])

	s.Equal([]string{"Status", "Age"}, summaryOrder(doc))

	object := doc["object"].(map[string]any)
	s.NotContains(object["spec"], "containers")
	s.NotContains(object["spec"], "initContainers")
	s.NotContains(object["status"], "containerStatuses")
	s.NotContains(object["status"], "initContainerStatuses")
	s.NotContains(object["metadata"], "ownerReferences", "owners are only the top-level key at standard")
	s.Equal("web-abc", doc["ownerReferences"].([]any)[0].(map[string]any)["name"])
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
	s.EqualError(err, "object lacks kind or apiVersion")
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
	s.Require().Len(statuses, 2) // the init status without spec, then app
	s.Equal("app", statuses[1].(map[string]any)["name"])
	s.Equal("app", containerStatuses(pod, VerbosityFull)[1].(map[string]any)["name"], "full skips the string element too")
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
	body := resultText(s.T(), res, 0)
	s.True(strings.HasPrefix(body, "object:"), "no summary: object comes first")
	s.Less(strings.Index(body, "\nownerReferences:"), strings.Index(body, "\ncontainerStatuses:"))
	s.Less(strings.Index(body, "\ncontainerStatuses:"), strings.Index(body, "\nevents:"))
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

func (s *describeSuite) TestDescribeState() {
	s.Equal("running startedAt=t", describeState(map[string]any{"running": map[string]any{"startedAt": "t"}}))
	s.Equal("waiting reason=CrashLoopBackOff", describeState(map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff", "message": "back-off"}}))
	s.Equal("terminated reason=Error exitCode=1 finishedAt=f", describeState(map[string]any{"terminated": map[string]any{
		"finishedAt": "f", "exitCode": int64(1), "reason": "Error", "message": "boom", "containerID": "id", "signal": "",
	}}))
	s.Equal("terminated reason=R exitCode=9 signal=15 startedAt=s finishedAt=f", describeState(map[string]any{"terminated": map[string]any{
		"finishedAt": "f", "startedAt": "s", "signal": int64(15), "exitCode": int64(9), "reason": "R",
	}}))
	s.Equal("running", describeState(map[string]any{"running": map[string]any{}}))
	s.Equal("", describeState(nil))
	s.Equal("", describeState(map[string]any{}))
	s.Equal(fmt.Sprint(map[string]any{"a": 1, "b": 2}), describeState(map[string]any{"a": 1, "b": 2}))
	s.Equal("text", describeState("text"))
	s.Equal("map[running:x]", describeState(map[string]any{"running": "x"}))
}

func (s *describeSuite) TestDescribeQuantities() {
	s.Equal("cpu=100m memory=128Mi", describeQuantities(map[string]any{"memory": "128Mi", "cpu": "100m"}))
	s.Equal("", describeQuantities(nil))
	s.Equal("", describeQuantities(map[string]any{}))
	s.Equal("pods=3", describeQuantities(map[string]any{"pods": int64(3)}))
	s.Equal("cpu=11m ephemeral-storage=10Mi memory=22Mi",
		describeQuantities(map[string]any{"memory": "22549999", "cpu": "11m", "ephemeral-storage": "10500k"}))
	s.Equal("cpu=500m ephemeral-storage=1Gi memory=2Gi nvidia.com/gpu=1 pods=3",
		describeQuantities(map[string]any{"pods": int64(3), "memory": "2Gi", "nvidia.com/gpu": "1", "cpu": "0.5", "ephemeral-storage": "1Gi"}))
}

func (s *describeSuite) TestStandardOpsPodVolumesOwnersAndQuantities() {
	in := DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1", Namespace: "prod"}
	c := newGetCluster(tableClient("prod", podTable7()), podOpsFixture())
	c.core = eventsClient(nil, nil)
	res, err := s.call(c, in)
	s.Require().NoError(err)
	text := resultText(s.T(), res, 0)

	s.Len(yamlLines(text, "volumes"), 15)
	s.Equal(1, strings.Count(text, "ownerReferences:"))
	s.Contains(text, "\nownerReferences:\n")
	s.NotContains(text, opsVolumeSecretMarker)
	s.NotContains(text, opsVolumeClaimMarker)
	s.Len(yamlLines(text, "labels"), 13, "12 labels are kept")
	s.NotRegexp(`(requests|limits): .*\d{7}`, text)
	s.Contains(text, "limits: cpu=500m ephemeral-storage=1Gi memory=2Gi\n")
	s.Contains(text, "requests: cpu=11m ephemeral-storage=10Mi memory=22Mi\n")

	var doc map[string]any
	s.Require().NoError(yaml.Unmarshal([]byte(text), &doc))
	object := doc["object"].(map[string]any)
	s.NotContains(object["metadata"], "ownerReferences")
	s.Equal("kube-api-access-x7k2p (projected)", object["spec"].(map[string]any)["volumes"].([]any)[0])

	before, err := withOriginalVolumesAndOwners(podOpsFixture(), text)
	s.Require().NoError(err)
	s.GreaterOrEqual(countLines(before)-countLines(text), 30)
}

func (s *describeSuite) TestStandardDeploymentOwnersAndTemplateVolumes() {
	dep := deployment7Fixture()
	_ = unstructured.SetNestedSlice(dep.Object, []any{map[string]any{"apiVersion": "v1", "kind": "Namespace", "name": "prod", "uid": "u"}}, "metadata", "ownerReferences")
	res, err := s.call(s.cluster(nil, dep), standardDeployment())
	s.Require().NoError(err)
	text := resultText(s.T(), res, 0)
	s.Equal(1, strings.Count(text, "ownerReferences:"))
	s.Contains(text, "\nownerReferences:\n")
	s.Contains(text, "volumes: <8 items>")
}

func (s *describeSuite) TestFullKeepsVolumesAndBothOwnerReferences() {
	in := DescribeInput{Verbosity: "full", Resource: "pods", Name: "web-1", Namespace: "prod"}
	c := newGetCluster(tableClient("prod", podTable7()), podOpsFixture())
	c.core = eventsClient(nil, nil)
	doc, err := s.describe(c, in)
	s.Require().NoError(err)
	object := doc["object"].(map[string]any)
	s.Contains(object["metadata"], "ownerReferences")
	s.Contains(doc, "ownerReferences")
	volumes := object["spec"].(map[string]any)["volumes"].([]any)
	s.Len(volumes, 14)
	s.Equal(map[string]any{"secretName": opsVolumeSecretMarker, "defaultMode": float64(420)}, volumes[2].(map[string]any)["secret"])
}

func (s *describeSuite) shaped(obj *unstructured.Unstructured) map[string]any {
	shaped, err := ShapeObject(obj, VerbosityStandard)
	s.Require().NoError(err)
	return shaped
}

func (s *describeSuite) TestPodContainerSummaryOrderAndTypes() {
	entries := podContainerSummary(s.shaped(pod7Fixture()))
	s.Require().Len(entries, 10)
	var got []string
	for _, e := range entries {
		m := e.(map[string]any)
		got = append(got, fmt.Sprintf("%s:%v", m["name"], m["type"]))
	}
	s.Equal([]string{
		"migrate:init", "log-shipper:sidecar", "app:<nil>", "c1:<nil>", "c2:<nil>", "c3:<nil>", "c4:<nil>", "c5:<nil>", "c6:<nil>", "debugger:ephemeral",
	}, got)

	app := entries[2].(map[string]any)
	s.Equal(map[string]any{
		"name": "app", "image": "nginx:1.27", "ready": true, "restartCount": int64(2),
		"state":     "running startedAt=2026-12-10T09:00:00Z",
		"lastState": "terminated reason=Error exitCode=1 finishedAt=2026-12-10T08:59:00Z",
		"requests":  "cpu=100m memory=128Mi", "limits": "cpu=500m memory=256Mi",
	}, app)
	for _, e := range entries {
		for k := range e.(map[string]any) {
			s.Contains([]string{"name", "image", "type", "ready", "restartCount", "state", "lastState", "requests", "limits"}, k)
		}
	}
}

func (s *describeSuite) TestPodContainerSummaryMergeRules() {
	shaped := map[string]any{
		"spec": map[string]any{
			"initContainers": []any{
				map[string]any{"name": "plain", "image": "i", "restartPolicy": "Never"},
				"skipped",
			},
			"containers": []any{
				map[string]any{"name": "b", "image": "spec-image"},
				map[string]any{"name": "a", "image": "a-image"},
			},
		},
		"status": map[string]any{
			"containerStatuses": []any{
				map[string]any{"name": "ghost", "image": "g"},
				map[string]any{"name": "a", "image": "status-image", "ready": false},
				42,
			},
		},
	}
	got := podContainerSummary(shaped)
	s.Equal([]any{
		map[string]any{"name": "plain", "image": "i", "type": "init"},
		map[string]any{"name": "b", "image": "spec-image"},
		map[string]any{"name": "a", "image": "status-image", "ready": false},
		map[string]any{"name": "ghost", "image": "g"},
	}, got)
}

func (s *describeSuite) TestPodContainerSummaryEmptyAndPure() {
	got := podContainerSummary(map[string]any{})
	s.NotNil(got)
	s.Empty(got)

	pod := s.shaped(pod7Fixture())
	snapshot := s.shaped(pod7Fixture())
	podContainerSummary(pod)
	s.Equal(snapshot, pod)
}

func (s *describeSuite) TestContainerStatusesStandardReadsRedactedShape() {
	pod := pod7Fixture()
	s.Equal(podContainerSummary(s.shaped(pod)), containerStatuses(pod, VerbosityStandard))
	s.Empty(containerStatuses(&unstructured.Unstructured{Object: map[string]any{}}, VerbosityStandard), "an invalid object yields no entries")
}

func (s *describeSuite) TestPodEnvLiteralOnlyAtFull() {
	in := DescribeInput{Resource: "pods", Name: "web-1", Namespace: "prod"}
	for v, want := range map[string]bool{"minimal": false, "standard": false, "full": true} {
		in.Verbosity = v
		res, err := s.call(s.cluster(nil, pod7Fixture()), in)
		s.Require().NoError(err)
		s.Equal(want, strings.Contains(resultText(s.T(), res, 0), podEnvMarker), v)
	}
}

// topLevelOffsets returns the offsets of the given top-level keys in text.
func topLevelOffsets(text string, keys ...string) []int {
	out := make([]int, len(keys))
	for i, k := range keys {
		if strings.HasPrefix(text, k+":") {
			out[i] = 0
			continue
		}
		out[i] = strings.Index(text, "\n"+k+":")
	}
	return out
}

func (s *describeSuite) TestStandardKeyOrderInRenderedText() {
	c := newGetCluster(tableClient("prod", podTable7()), pod7Fixture())
	c.core = eventsClient(s.podEvents(), nil)
	res, err := s.call(c, DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	text := resultText(s.T(), res, 0)
	offsets := topLevelOffsets(text, "summary", "object", "ownerReferences", "containerStatuses", "events")
	s.Equal(0, offsets[0])
	for i := 1; i < len(offsets); i++ {
		s.Greater(offsets[i], offsets[i-1], "key %d out of order", i)
	}
}

func (s *describeSuite) TestNameOnlyTableStartsWithObject() {
	table := oneRowTable([]metav1.TableColumnDefinition{{Name: "Name"}}, "web-1")
	c := newGetCluster(tableClient("prod", table), podFixture())
	c.core = eventsClient(nil, nil)
	res, err := s.call(c, DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	s.True(strings.HasPrefix(resultText(s.T(), res, 0), "object:"))
}

func (s *describeSuite) TestFullKeysStayAlphabetical() {
	res, err := s.call(s.cluster(s.podEvents(), podFixture()), DescribeInput{Verbosity: "full", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	offsets := topLevelOffsets(resultText(s.T(), res, 0), "containerStatuses", "events", "object", "ownerReferences")
	s.Less(offsets[0], offsets[1])
	s.Less(offsets[1], offsets[2])
	s.Less(offsets[2], offsets[3])
}

func (s *describeSuite) TestPendingPodListsContainersWithoutStatusKeys() {
	pod := unstructuredObject("v1", "Pod", "prod", "pending", map[string]any{
		"spec": map[string]any{"containers": []any{map[string]any{
			"name": "app", "image": "nginx", "resources": map[string]any{"limits": map[string]any{"cpu": "1"}},
		}}},
	})
	doc, err := s.describe(s.cluster(nil, pod), DescribeInput{Verbosity: "standard", Resource: "pods", Name: "pending", Namespace: "prod"})
	s.Require().NoError(err)
	s.Equal([]any{map[string]any{"name": "app", "image": "nginx", "limits": "cpu=1"}}, doc["containerStatuses"])
}

func (s *describeSuite) TestFixtureSizes() {
	text := func(c *fakeCluster, resource, name string) string {
		res, err := s.call(c, DescribeInput{Verbosity: "standard", Resource: resource, Name: name, Namespace: "prod"})
		s.Require().NoError(err)
		return resultText(s.T(), res, 0)
	}
	pod := newGetCluster(tableClient("prod", podTable7()), pod7Fixture())
	pod.core = eventsClient(nil, nil)
	std := text(pod, "pods", "web-1")
	old, err := preSprintStandard(pod7Fixture(), std)
	s.Require().NoError(err)
	s.Less(strings.Count(std, "\n"), 150)
	s.LessOrEqual(float64(strings.Count(std, "\n")), 0.4*float64(strings.Count(old, "\n")))
	var doc map[string]any
	s.Require().NoError(yaml.Unmarshal([]byte(std), &doc))
	s.Len(doc["containerStatuses"], 10)

	dep := newGetCluster(tableClient("prod", deploymentTable("stargate-dev")), deployment7Fixture())
	dep.core = eventsClient(nil, nil)
	std = text(dep, "deployments", "stargate-dev")
	s.Less(strings.Count(std, "\n"), 80)
	s.True(strings.HasPrefix(std, "summary:"))
	s.Contains(std, "- Images: nginx:1.27,envoy:v1.30\n")
}

func (s *describeSuite) TestStandardCollapsesIdenticalEvents() {
	events := append(typedEvents(), event("prod", "other-name", "Pod", "web-2", "uid-web-2", describeBase))
	doc, err := s.describe(s.cluster(events, podFixture()), DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	got := doc["events"].([]any)
	s.Require().Len(got, 3)
	merged := got[2].(map[string]any)
	s.EqualValues(10, merged["count"])
	s.Equal("2026-12-10T09:00:00Z", merged["firstTimestamp"])
	s.Equal("2026-12-10T11:58:00Z", merged["lastTimestamp"])
	s.Equal("Scheduled", got[0].(map[string]any)["reason"])
}

func (s *describeSuite) TestEventsCapCountsGroups() {
	var events []corev1.Event
	for i := 0; i < MaxDescribeEvents+5; i++ {
		e := event("prod", fmt.Sprintf("e%03d", i), "Pod", "web-1", "uid-web-1", describeBase.Add(time.Duration(i)*time.Second))
		e.Message = "same"
		events = append(events, e)
	}
	doc, err := s.describe(s.cluster(events, podFixture()), DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	got := doc["events"].([]any)
	s.Require().Len(got, 1)
	s.EqualValues(3*(MaxDescribeEvents+5), got[0].(map[string]any)["count"])
}

func (s *describeSuite) TestFullKeepsRawEvents() {
	doc, err := s.describe(s.cluster(typedEvents(), podFixture()), DescribeInput{Verbosity: "full", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	s.Len(doc["events"], 12)
}

func (s *describeSuite) TestEventEntryStandardIsOneEventGroup() {
	e := event("prod", "e", "Pod", "p", "", describeBase)
	e.Count = 0
	e.FirstTimestamp = metav1.NewTime(describeBase.Add(-time.Hour))
	entry, err := eventEntry(e, VerbosityStandard)
	s.Require().NoError(err)
	s.Equal(map[string]any{
		"type": "Warning", "reason": "BackOff", "message": "msg e", "count": int64(1),
		"firstTimestamp": "2026-01-01T11:00:00Z", "lastTimestamp": "2026-01-01T12:00:00Z",
	}, entry)
}

func (s *describeSuite) TestFullCapsRawEventsKeepingNewest() {
	var events []corev1.Event
	for i := 0; i < MaxDescribeEvents+5; i++ {
		events = append(events, event("prod", fmt.Sprintf("e%03d", i), "Pod", "web-1", "uid-web-1", describeBase.Add(time.Duration(i)*time.Second)))
	}
	doc, err := s.describe(s.cluster(events, podFixture()), DescribeInput{Verbosity: "full", Resource: "pods", Name: "web-1", Namespace: "prod"})
	s.Require().NoError(err)
	got := doc["events"].([]any)
	s.Require().Len(got, MaxDescribeEvents)
	s.Equal("e005", got[0].(map[string]any)["metadata"].(map[string]any)["name"])
}

func (s *describeSuite) TestPropertyCases() { runPropertyCases(s.T(), describePropertyCases()) }

// describePropertyCases returns the behavior cases of every describe input property.
func describePropertyCases() []propertyCase {
	pod := func(in DescribeInput) DescribeInput {
		if in.Verbosity == "" {
			in.Verbosity = "standard"
		}
		if in.Resource == "" {
			in.Resource = "pods"
		}
		if in.Name == "" {
			in.Name = "web-1"
		}
		if in.Namespace == "" {
			in.Namespace = "prod"
		}
		return in
	}
	rejectExact := func(property, scenario string, want error, in DescribeInput) propertyCase {
		return rejectionCaseOf(ToolDescribe, property, scenario, func(t *testing.T) {
			s := suiteFor(t, &describeSuite{})
			_, err := s.call(s.cluster(s.podEvents(), podFixture()), in)
			s.ErrorIs(err, want)
		})
	}
	reject := func(property, scenario string, want error, in DescribeInput) propertyCase {
		return rejectExact(property, scenario, want, pod(in))
	}
	podDoc := func(s *describeSuite, in DescribeInput) map[string]any {
		doc, err := s.describe(s.cluster(s.podEvents(), podFixture()), pod(in))
		s.Require().NoError(err)
		return doc
	}
	return []propertyCase{
		effectCaseOf(ToolDescribe, "verbosity", "minimal has no events or summary, standard has a summary", func(t *testing.T) {
			s := suiteFor(t, &describeSuite{})
			s.ElementsMatch([]string{"object", "ownerReferences"}, keysOf(podDoc(s, DescribeInput{Verbosity: "minimal"})))
			standard := podDoc(s, DescribeInput{})
			s.Contains(standard, "summary")
			s.Contains(standard, "events")
		}),
		effectCaseOf(ToolDescribe, "verbosity", "full keeps keys alphabetical", func(t *testing.T) {
			s := suiteFor(t, &describeSuite{})
			res, err := s.call(s.cluster(s.podEvents(), podFixture()), pod(DescribeInput{Verbosity: "full"}))
			s.Require().NoError(err)
			offsets := topLevelOffsets(resultText(t, res, 0), "containerStatuses", "events", "object", "ownerReferences")
			s.True(slices.IsSorted(offsets) && offsets[0] >= 0, "%v", offsets)
		}),
		reject("verbosity", "unknown value", ErrInvalidVerbosity, DescribeInput{Verbosity: "loud"}),
		rejectExact("verbosity", "empty value", ErrInvalidVerbosity, DescribeInput{Resource: "pods", Name: "web-1", Namespace: "prod"}),
		effectCaseOf(ToolDescribe, "resource", "plural, singular and short name describe the same object", func(t *testing.T) {
			s := suiteFor(t, &describeSuite{})
			want := podDoc(s, DescribeInput{Verbosity: "minimal"})
			for _, name := range []string{"pod", "po"} {
				s.Equal(want, podDoc(s, DescribeInput{Verbosity: "minimal", Resource: name}), name)
			}
		}),
		rejectExact("resource", "empty", ErrInvalidArgument, DescribeInput{Verbosity: "minimal", Name: "web-1", Namespace: "prod"}),
		reject("resource", "unknown", ErrUnknownResource, DescribeInput{Resource: "nope"}),
		effectCaseOf(ToolDescribe, "name", "selects the object and the events field selector", func(t *testing.T) {
			s := suiteFor(t, &describeSuite{})
			doc := podDoc(s, DescribeInput{Verbosity: "full"})
			s.Equal("web-1", doc["object"].(map[string]any)["metadata"].(map[string]any)["name"])
			s.Len(doc["events"], 2, "events of web-1 only")
		}),
		rejectExact("name", "empty", ErrInvalidArgument, DescribeInput{Verbosity: "standard", Resource: "pods", Namespace: "prod"}),
		effectCaseOf(ToolDescribe, "namespace", "selects the object and the event namespace", func(t *testing.T) {
			s := suiteFor(t, &describeSuite{})
			var listed []string
			c := s.cluster(nil, podFixture())
			c.core = eventsClient(s.podEvents(), &listed)
			_, err := s.describe(c, pod(DescribeInput{}))
			s.Require().NoError(err)
			s.Equal([]string{"prod"}, listed)
			_, err = s.describe(c, pod(DescribeInput{Namespace: "dev"}))
			s.True(apierrors.IsNotFound(err), "%v", err)
		}),
		effectCaseOf(ToolDescribe, "namespace", "cluster-scoped events are read from default", func(t *testing.T) {
			s := suiteFor(t, &describeSuite{})
			var listed []string
			c := newGetCluster(tableClient("", genericTable("n1")), unstructuredObject("v1", "Node", "", "n1", nil))
			c.core = eventsClient(nil, &listed)
			_, err := s.describe(c, DescribeInput{Verbosity: "standard", Resource: "nodes", Name: "n1"})
			s.Require().NoError(err)
			s.Equal([]string{"default"}, listed)
		}),
		rejectExact("namespace", "missing for a namespaced resource", ErrScope, DescribeInput{Verbosity: "standard", Resource: "pods", Name: "web-1"}),
		rejectExact("namespace", "set for a cluster-scoped resource", ErrScope, DescribeInput{Verbosity: "standard", Resource: "nodes", Name: "n1", Namespace: "prod"}),
	}
}
