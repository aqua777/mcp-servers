package k8s

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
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
	c := newGetCluster(nil, objs...)
	c.core = eventsClient(events, nil)
	return c
}

func (s *describeSuite) describe(c Cluster, in DescribeInput) (map[string]any, error) {
	res, _, err := (&server{cluster: c}).handleDescribe(context.Background(), nil, in)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	s.Require().NoError(yaml.Unmarshal([]byte(resultText(s.T(), res, 0)), &doc))
	return doc, nil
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
	c := newGetCluster(nil, unstructuredObject("v1", "Node", "", "n1", nil))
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
	c := newGetCluster(nil, podFixture())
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
