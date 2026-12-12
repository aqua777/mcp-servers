package k8s

import (
	"sort"
	"testing"

	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type yamlSuite struct{ suite.Suite }

func TestYAMLSuite(t *testing.T) { suite.Run(t, new(yamlSuite)) }

const secretPayload = "c2VjcmV0"

func secretFixture() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":      "db",
			"namespace": "prod",
			"managedFields": []any{
				map[string]any{"manager": "kubectl"},
			},
			"annotations": map[string]any{
				lastAppliedAnnotation: `{"data":{"pw":"` + secretPayload + `"}}`,
				"keep":                "me",
			},
		},
		"data":       map[string]any{"pw": secretPayload},
		"stringData": map[string]any{"user": "admin-secret"},
		"status":     map[string]any{"phase": "ok"},
	}}
}

func (s *yamlSuite) shape(obj *unstructured.Unstructured, v Verbosity) map[string]any {
	m, err := ShapeObject(obj, v)
	s.Require().NoError(err)
	return m
}

func (s *yamlSuite) TestMinimalKeepsFourFields() {
	m := s.shape(secretFixture(), VerbosityMinimal)
	s.Equal(map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": "db", "namespace": "prod"},
	}, m)
}

func (s *yamlSuite) TestMinimalClusterScopedOmitsNamespace() {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Node",
		"metadata": map[string]any{"name": "n1", "namespace": ""},
	}}
	m := s.shape(obj, VerbosityMinimal)
	s.Equal(map[string]any{"name": "n1"}, m["metadata"])

	delete(obj.Object, "metadata")
	m = s.shape(obj, VerbosityMinimal)
	s.Equal(map[string]any{}, m["metadata"])
}

func (s *yamlSuite) TestStandardTrimsNoiseKeepsRest() {
	m := s.shape(secretFixture(), VerbosityStandard)
	meta := m["metadata"].(map[string]any)
	s.NotContains(meta, "managedFields")
	s.Equal(map[string]any{"keep": "me"}, meta["annotations"])
	s.Equal(map[string]any{"phase": "ok"}, m["status"])
	s.Equal(map[string]any{"pw": RedactedValue}, m["data"])
}

func (s *yamlSuite) TestStandardDropsEmptiedAnnotations() {
	obj := secretFixture()
	delete(obj.Object["metadata"].(map[string]any)["annotations"].(map[string]any), "keep")
	meta := s.shape(obj, VerbosityStandard)["metadata"].(map[string]any)
	s.NotContains(meta, "annotations")
}

func (s *yamlSuite) TestStandardWithoutMetadata() {
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Node"}}
	s.Equal(map[string]any{"apiVersion": "v1", "kind": "Node"}, s.shape(obj, VerbosityStandard))
}

func (s *yamlSuite) TestFullKeepsManagedFieldsRedactsAnnotation() {
	m := s.shape(secretFixture(), VerbosityFull)
	meta := m["metadata"].(map[string]any)
	s.Contains(meta, "managedFields")
	ann := meta["annotations"].(map[string]any)
	s.Equal(RedactedValue, ann[lastAppliedAnnotation])
	s.Equal("me", ann["keep"])
	s.Equal(map[string]any{"user": RedactedValue}, m["stringData"])
}

func (s *yamlSuite) TestNonMapDataReplacedWholesale() {
	obj := secretFixture()
	obj.Object["data"] = "raw-" + secretPayload
	s.Equal(RedactedValue, s.shape(obj, VerbosityStandard)["data"])
}

func (s *yamlSuite) TestEmptyDataStaysEmpty() {
	obj := secretFixture()
	obj.Object["data"] = map[string]any{}
	s.Equal(map[string]any{}, s.shape(obj, VerbosityFull)["data"])
}

func (s *yamlSuite) TestOnlyCoreSecretRedacted() {
	cm := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "c"},
		"data":     map[string]any{"k": "visible"},
	}}
	s.Equal(map[string]any{"k": "visible"}, s.shape(cm, VerbosityFull)["data"])

	crd := secretFixture()
	crd.Object["apiVersion"] = "example.com/v1"
	s.Equal(map[string]any{"pw": secretPayload}, s.shape(crd, VerbosityFull)["data"])
}

func (s *yamlSuite) TestInputNotMutated() {
	for _, v := range []Verbosity{VerbosityMinimal, VerbosityStandard, VerbosityFull} {
		obj := secretFixture()
		want := obj.DeepCopy()
		m := s.shape(obj, v)
		s.Equal(want.Object, obj.Object, v)
		m["extra"] = true
		s.NotContains(obj.Object, "extra")
	}
}

func (s *yamlSuite) TestNoPayloadInAnyOutput() {
	for _, v := range []Verbosity{VerbosityMinimal, VerbosityStandard, VerbosityFull} {
		out, err := FormatObject(secretFixture(), v)
		s.Require().NoError(err)
		s.NotContains(out, secretPayload, v)
		s.NotContains(out, "admin-secret", v)
	}
}

func (s *yamlSuite) TestFormatObjectYAML() {
	out, err := FormatObject(secretFixture(), VerbosityMinimal)
	s.Require().NoError(err)
	s.Equal("apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  namespace: prod\n", out)
}

func (s *yamlSuite) TestFormatObjectErrors() {
	_, err := FormatObject(nil, VerbosityFull)
	s.Error(err)
	_, err = ShapeObject(&unstructured.Unstructured{Object: map[string]any{"kind": "Pod"}}, VerbosityFull)
	s.Error(err)
	_, err = ShapeObject(&unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1"}}, VerbosityFull)
	s.Error(err)
}

func (s *yamlSuite) TestFormatValue() {
	out, err := FormatValue(map[string]any{"b": []string{"x"}, "a": 1})
	s.Require().NoError(err)
	s.Equal("a: 1\nb:\n- x\n", out)

	_, err = FormatValue(make(chan int))
	s.Error(err)
}

func (s *yamlSuite) TestListsRedactedRecursively() {
	sl := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "SecretList",
		"items": []any{secretFixture().Object},
	}}
	l := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "List",
		"items": []any{
			secretFixture().Object,
			map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]any{"k": "visible"}},
			"not-a-map",
			map[string]any{"apiVersion": "v1", "kind": "List", "items": []any{secretFixture().Object}},
		},
	}}
	for _, v := range []Verbosity{VerbosityStandard, VerbosityFull} {
		for _, o := range []*unstructured.Unstructured{sl, l} {
			out, err := FormatObject(o, v)
			s.Require().NoError(err)
			s.NotContains(out, secretPayload)
		}
	}
	out, err := FormatObject(l, VerbosityFull)
	s.Require().NoError(err)
	s.Contains(out, "visible")
}

func (s *yamlSuite) TestSecretWithoutMetadataIsShaped() {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret", "data": map[string]any{"pw": secretPayload},
	}}
	m := s.shape(obj, VerbosityFull)
	s.Equal(map[string]any{"pw": RedactedValue}, m["data"])
	s.NotContains(m, "metadata")
}

// nest wraps leaf under keys, outermost first: nest(x, "a", "b") is
// {a: {b: x}}. The value of the first key is at depth 1.
func nest(leaf any, keys ...string) map[string]any {
	out := map[string]any{keys[len(keys)-1]: leaf}
	for i := len(keys) - 2; i >= 0; i-- {
		out = map[string]any{keys[i]: out}
	}
	return out
}

func (s *yamlSuite) TestTrimRemovesAnnotationsAtEveryDepth() {
	in := map[string]any{
		"metadata": map[string]any{"name": "x", "annotations": map[string]any{"a": "b"}},
		"spec": map[string]any{
			"template":             map[string]any{"metadata": map[string]any{"annotations": map[string]any{"c": "d"}, "labels": map[string]any{"l": "v"}}},
			"volumeClaimTemplates": []any{map[string]any{"metadata": map[string]any{"annotations": map[string]any{"e": "f"}}}},
			"deep":                 nest(map[string]any{"annotations": map[string]any{"g": "h"}, "k": "v"}, "a", "b"),
		},
	}
	out := trimForSummary(in, false)
	s.Equal(map[string]any{"name": "x"}, out["metadata"])
	spec := out["spec"].(map[string]any)
	s.Equal(map[string]any{"metadata": map[string]any{"labels": "<1 fields>"}}, spec["template"])
	s.Equal([]any{map[string]any{"metadata": map[string]any{}}}, spec["volumeClaimTemplates"], "emptied map is not a placeholder")
	s.Equal(map[string]any{"a": map[string]any{"b": "<1 fields>"}}, spec["deep"],
		"annotations beyond the cap are removed before counting")
}

func (s *yamlSuite) TestTrimKeepsNonMapAnnotations() {
	in := map[string]any{"spec": map[string]any{"annotations": "text", "other": map[string]any{"annotations": []any{"x"}}}}
	s.Equal(in, trimForSummary(in, false))
}

func (s *yamlSuite) TestCapDepthBoundary() {
	s.Require().Equal(3, MaxDescribeDepth, "test fixtures assume the spec value")
	atCap := map[string]any{
		"str": "v", "num": 1.5, "bool": false, "nil": nil,
		"child": map[string]any{"x": "y"}, "items": []any{"p", "q"},
		"emptyMap": map[string]any{}, "emptyList": []any{},
	}
	out := trimForSummary(nest(atCap, "k1", "k2", "k3"), false)
	got := out["k1"].(map[string]any)["k2"].(map[string]any)["k3"].(map[string]any)
	want := map[string]any{
		"str": "v", "num": 1.5, "bool": false, "nil": nil,
		"child": "<1 fields>", "items": "<2 items>",
		"emptyMap": map[string]any{}, "emptyList": []any{},
	}
	s.Equal(want, got, "a map at the cap is expanded; its container children are replaced")

	below := trimForSummary(nest(map[string]any{"x": "y"}, "k1", "k2", "k3", "k4"), false)
	s.Equal(map[string]any{"k1": map[string]any{"k2": map[string]any{"k3": map[string]any{"k4": "<1 fields>"}}}}, below)
}

func (s *yamlSuite) TestCapDepthLists() {
	in := map[string]any{
		"a": map[string]any{
			"scalars": []any{"x", int64(1), true, nil},
			"maps":    []any{map[string]any{"name": "n", "inner": map[string]any{"k": map[string]any{"z": 1}}}},
			"nested":  []any{[]any{map[string]any{"v": "w"}}},
			"b":       map[string]any{"c": map[string]any{"list": []any{"x", "y", "z"}}},
		},
	}
	a := trimForSummary(in, false)["a"].(map[string]any)
	s.Equal([]any{"x", int64(1), true, nil}, a["scalars"])
	s.Equal([]any{map[string]any{"name": "n", "inner": map[string]any{"k": "<1 fields>"}}}, a["maps"])
	s.Equal([]any{[]any{map[string]any{"v": "w"}}}, a["nested"], "nested lists keep the list's depth")
	s.Equal(map[string]any{"c": map[string]any{"list": "<3 items>"}}, a["b"])
}

func podContainersDoc() map[string]any {
	list := func(name string) []any { return []any{map[string]any{"name": name}} }
	return map[string]any{
		"spec": map[string]any{
			"containers": list("a"), "initContainers": list("i"), "ephemeralContainers": list("e"),
			"nodeName": "n1",
		},
		"status": map[string]any{
			"containerStatuses": list("a"), "initContainerStatuses": list("i"), "ephemeralContainerStatuses": list("e"),
			"conditions": []any{map[string]any{"type": "Ready"}},
		},
	}
}

func (s *yamlSuite) TestTrimPodContainerRemoval() {
	got := trimForSummary(podContainersDoc(), true)
	s.ElementsMatch([]string{"nodeName"}, keysOf(got["spec"].(map[string]any)))
	s.ElementsMatch([]string{"conditions"}, keysOf(got["status"].(map[string]any)))

	kept := trimForSummary(podContainersDoc(), false)
	s.Len(kept["spec"], 4)
	s.Len(kept["status"], 4)

	s.Equal(map[string]any{"kind": "Pod"}, trimForSummary(map[string]any{"kind": "Pod"}, true), "no spec or status map is fine")
	s.Equal(map[string]any{"spec": "x"}, trimForSummary(map[string]any{"spec": "x"}, true), "a non-map spec is kept")
}

func (s *yamlSuite) TestTrimPodContainerRemovalIdempotentAndPure() {
	in := podContainersDoc()
	once := trimForSummary(in, true)
	s.Equal(podContainersDoc(), in, "input not mutated")
	s.Equal(once, trimForSummary(once, true))
}

func (s *yamlSuite) TestFormatOrderedListedKeysFirstThenAlphabetical() {
	doc := map[string]any{"zeta": "z", "alpha": "a", "events": []any{"e"}, "summary": "s", "object": map[string]any{"k": "v"}}
	out, err := FormatOrdered(doc, []string{"summary", "object", "missing", "events"})
	s.Require().NoError(err)
	s.Equal("summary: s\nobject:\n  k: v\nevents:\n- e\nalpha: a\nzeta: z\n", out)
}

func (s *yamlSuite) TestFormatOrderedEmptyOrderEqualsFormatValue() {
	doc := deployment7Fixture().Object
	want, err := FormatValue(doc)
	s.Require().NoError(err)
	for _, order := range [][]string{nil, {}} {
		got, err := FormatOrdered(doc, order)
		s.Require().NoError(err)
		s.Equal(want, got)
	}
	keys := keysOf(doc)
	sort.Strings(keys)
	got, err := FormatOrdered(doc, keys)
	s.Require().NoError(err)
	s.Equal(want, got, "the alphabetical order equals FormatValue")
}

func (s *yamlSuite) TestFormatOrderedErrors() {
	_, err := FormatOrdered(nil, nil)
	s.ErrorContains(err, "document is nil")
	_, err = FormatOrdered(map[string]any{"a": 1}, []string{"a", "a"})
	s.ErrorContains(err, "duplicate")
	_, err = FormatOrdered(map[string]any{"a": make(chan int)}, []string{"a"})
	s.ErrorContains(err, "marshaling YAML")
}

func (s *yamlSuite) TestTrimKeepsDeploymentStatusReadable() {
	obj := deployment7Fixture()
	got, err := ShapeForDescribe(obj, VerbosityStandard)
	s.Require().NoError(err)
	s.Equal(obj.Object["status"], got["status"])
}

func (s *yamlSuite) TestTrimIdempotentAndDoesNotMutate() {
	in := deployment7Fixture().Object
	snapshot := deployment7Fixture().Object
	once := trimForSummary(in, false)
	s.Equal(snapshot, in)
	s.Equal(once, trimForSummary(once, true), "a second pass changes nothing")

	pod := map[string]any{"status": map[string]any{"containerStatuses": []any{map[string]any{"name": "a"}}, "x": map[string]any{"y": map[string]any{"z": map[string]any{"w": "v"}}}}}
	podSnapshot := map[string]any{"status": map[string]any{"containerStatuses": []any{map[string]any{"name": "a"}}, "x": map[string]any{"y": map[string]any{"z": map[string]any{"w": "v"}}}}}
	out := trimForSummary(pod, true)
	s.Equal(podSnapshot, pod)
	out["status"].(map[string]any)["x"].(map[string]any)["y"] = "changed"
	s.Equal(podSnapshot, pod, "mutating the result leaves the input alone")
}

func (s *yamlSuite) TestShapeForDescribe() {
	obj := deployment7Fixture()
	for _, v := range []Verbosity{VerbosityMinimal, VerbosityFull} {
		want, err := ShapeObject(obj, v)
		s.Require().NoError(err)
		got, err := ShapeForDescribe(obj, v)
		s.Require().NoError(err)
		s.Equal(want, got, string(v))
	}
	std, err := ShapeForDescribe(obj, VerbosityStandard)
	s.Require().NoError(err)
	out, err := FormatValue(std)
	s.Require().NoError(err)
	s.NotContains(out, "annotations")
	s.Contains(out, "<7 items>")
	s.Contains(out, "<8 items>")

	_, err = ShapeForDescribe(nil, VerbosityStandard)
	s.EqualError(err, "object is nil")
	_, err = ShapeForDescribe(&unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{}}}, VerbosityStandard)
	s.EqualError(err, "object lacks kind or apiVersion")
}

func (s *yamlSuite) TestShapeForDescribeKeepsStatusesOfNonCorePod() {
	status := map[string]any{"containerStatuses": []any{map[string]any{"name": "a"}}, "initContainerStatuses": []any{map[string]any{"name": "i"}}}
	for apiVersion, wantKept := range map[string]bool{"example.com/v1": true, "v1": false} {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": apiVersion, "kind": "Pod",
			"metadata": map[string]any{"name": "p"},
			"status":   map[string]any{"containerStatuses": status["containerStatuses"], "initContainerStatuses": status["initContainerStatuses"]},
		}}
		got, err := ShapeForDescribe(obj, VerbosityStandard)
		s.Require().NoError(err)
		st := got["status"].(map[string]any)
		s.Equal(wantKept, st["containerStatuses"] != nil, apiVersion)
		s.Equal(wantKept, st["initContainerStatuses"] != nil, apiVersion)
	}
}

func (s *yamlSuite) TestShapeForDescribeRedactsSecretListItems() {
	item := func(name string) map[string]any {
		return map[string]any{
			"metadata": map[string]any{"name": name, "annotations": map[string]any{lastAppliedAnnotation: `{"data":{"pw":"` + secretPayload + `"}}`}},
			"data":     map[string]any{"pw": secretPayload},
		}
	}
	for _, kind := range []string{"SecretList", "List"} {
		items := []any{item("a")}
		if kind == "List" {
			items[0].(map[string]any)["apiVersion"] = "v1"
			items[0].(map[string]any)["kind"] = "Secret"
		}
		obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": kind, "items": items}}
		got, err := ShapeForDescribe(obj, VerbosityStandard)
		s.Require().NoError(err, kind)
		it := got["items"].([]any)[0].(map[string]any)
		s.Equal(map[string]any{"pw": RedactedValue}, it["data"], kind)
		s.NotContains(it["metadata"], "annotations", kind)
		out, err := FormatValue(got)
		s.Require().NoError(err)
		s.NotContains(out, secretPayload, kind)
	}
}

func (s *yamlSuite) TestShapeForDescribeRedactsBeforeTrimming() {
	obj := secretFixture()
	snapshot := secretFixture().Object
	got, err := ShapeForDescribe(obj, VerbosityStandard)
	s.Require().NoError(err)
	s.Equal(snapshot, obj.Object)
	s.Equal(map[string]any{"pw": RedactedValue}, got["data"])
	s.Equal(map[string]any{"user": RedactedValue}, got["stringData"])
	s.NotContains(got["metadata"], "annotations")
	out, err := FormatValue(got)
	s.Require().NoError(err)
	s.NotContains(out, secretPayload)
	s.NotContains(out, "admin-secret")
}
