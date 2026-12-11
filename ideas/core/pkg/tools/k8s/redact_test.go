package k8s

import (
	"testing"

	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type redactTestSuite struct {
	suite.Suite
}

func TestRedactTestSuite(t *testing.T) {
	suite.Run(t, new(redactTestSuite))
}

func (s *redactTestSuite) TestCleanObjectRemovesNoise() {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"kind": "Pod",
		"metadata": map[string]any{
			"name":          "p",
			"managedFields": []any{map[string]any{"manager": "kubectl"}},
			"annotations": map[string]any{
				lastAppliedAnnotation: "{}",
				"keep":                "me",
			},
		},
	}}
	got := cleanObject(obj)
	s.Same(obj, got)
	s.NotContains(got.Object["metadata"], "managedFields")
	s.Equal(map[string]string{"keep": "me"}, got.GetAnnotations())
}

func (s *redactTestSuite) TestCleanObjectDropsEmptyAnnotations() {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{lastAppliedAnnotation: "{}"}},
	}}
	s.Empty(cleanObject(obj).GetAnnotations())
}

func (s *redactTestSuite) TestCleanObjectNoOpWithoutThem() {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "p", "annotations": map[string]any{"a": "b"}},
	}}
	before := obj.DeepCopy()
	cleanObject(obj)
	s.Equal(before.Object, obj.Object)

	bare := &unstructured.Unstructured{Object: map[string]any{"kind": "Pod"}}
	cleanObject(bare)
	s.Equal(map[string]any{"kind": "Pod"}, bare.Object)
}

func (s *redactTestSuite) TestIsSecretResource() {
	s.True(isSecretResource(APIResource{Name: "secrets"}))
	s.False(isSecretResource(APIResource{Name: "secrets", Group: "other.io"}))
	s.False(isSecretResource(APIResource{Name: "pods"}))
}
