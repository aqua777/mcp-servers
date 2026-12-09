package k8s

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// lastAppliedAnnotation is the kubectl annotation holding a full copy of the
// previously applied manifest.
const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// cleanObject removes metadata.managedFields and the
// kubectl.kubernetes.io/last-applied-configuration annotation from obj in place
// and returns it. Secret data is not handled here (secrets are refused earlier).
func cleanObject(obj *unstructured.Unstructured) *unstructured.Unstructured {
	unstructured.RemoveNestedField(obj.Object, "metadata", "managedFields")
	annotations := obj.GetAnnotations()
	if _, ok := annotations[lastAppliedAnnotation]; ok {
		delete(annotations, lastAppliedAnnotation)
		obj.SetAnnotations(annotations)
	}
	return obj
}

// isSecretResource reports whether r is the core/v1 secrets resource.
func isSecretResource(r APIResource) bool {
	return r.Group == "" && r.Name == "secrets"
}
