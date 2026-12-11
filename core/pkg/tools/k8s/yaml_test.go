package k8s

import (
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
