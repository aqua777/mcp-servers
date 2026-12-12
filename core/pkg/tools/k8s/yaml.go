package k8s

import (
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// RedactedValue replaces every Secret data/stringData value.
const RedactedValue = "<redacted>"

// lastAppliedAnnotation embeds a full copy of the applied object, including
// Secret payloads.
const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// FormatObject renders one object as YAML for the given verbosity. It always
// applies Secret redaction first; there is no way to obtain an unredacted
// rendering through this package. See ShapeObject for the shaping rules.
//
// Returns:
//
//	YAML text via sigs.k8s.io/yaml, keys sorted, trailing newline
//
// Raises:
//
//	error: obj is nil
//	error: obj lacks kind or apiVersion
//	error: YAML marshaling failed
func FormatObject(obj *unstructured.Unstructured, v Verbosity) (string, error) {
	shaped, err := ShapeObject(obj, v)
	if err != nil {
		return "", err
	}
	return FormatValue(shaped)
}

// FormatValue marshals an arbitrary JSON-compatible value (maps, slices,
// scalars) to YAML. It performs no redaction and is only used for values
// built by this package from non-Secret data.
//
// Raises:
//
//	error: value is not JSON-marshalable
func FormatValue(value any) (string, error) {
	out, err := yaml.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("marshaling YAML: %w", err)
	}
	return string(out), nil
}

// ShapeObject is the shared redact-then-shape step used by FormatObject and
// by describe. It returns a new map; the input is not mutated.
//
// Redaction (all verbosities, before shaping): for apiVersion v1, kind Secret,
// every value under top-level data and stringData maps becomes RedactedValue
// (keys preserved); a non-map data/stringData is replaced wholesale; the
// last-applied-configuration annotation is replaced by RedactedValue.
//
// Shaping:
//
//	minimal:  keep only apiVersion, kind, metadata.name, metadata.namespace
//	standard: delete metadata.managedFields and the last-applied annotation
//	full:     keep everything
//
// Raises:
//
//	error: obj is nil or lacks kind/apiVersion
func ShapeObject(obj *unstructured.Unstructured, v Verbosity) (map[string]any, error) {
	if obj == nil {
		return nil, fmt.Errorf("object is nil")
	}
	if obj.GetKind() == "" || obj.GetAPIVersion() == "" {
		return nil, fmt.Errorf("object lacks kind or apiVersion")
	}
	cp := obj.DeepCopy().Object
	redactObject(cp)
	switch v {
	case VerbosityMinimal:
		return minimalObject(cp), nil
	case VerbosityStandard:
		trimNoise(cp)
	}
	return cp, nil
}

// redactObject redacts a core v1 Secret, and recursively the items of a core
// v1 SecretList (every item is a Secret) or List (items redacted by their own
// kind).
func redactObject(obj map[string]any) {
	if obj["apiVersion"] != "v1" {
		return
	}
	switch obj["kind"] {
	case "Secret":
		redactSecret(obj)
	case "SecretList", "List":
		items, _ := obj["items"].([]any)
		for _, it := range items {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			if obj["kind"] == "SecretList" {
				redactSecret(m)
			} else {
				redactObject(m)
			}
		}
	}
}

// redactSecret replaces the Secret payload and the last-applied annotation,
// which embeds a copy of the payload.
func redactSecret(obj map[string]any) {
	for _, field := range []string{"data", "stringData"} {
		cur, ok := obj[field]
		if !ok {
			continue
		}
		m, isMap := cur.(map[string]any)
		if !isMap {
			obj[field] = RedactedValue
			continue
		}
		for k := range m {
			m[k] = RedactedValue
		}
	}
	if ann := annotations(obj); ann != nil {
		if _, ok := ann[lastAppliedAnnotation]; ok {
			ann[lastAppliedAnnotation] = RedactedValue
		}
	}
}

// minimalObject keeps only apiVersion, kind, metadata.name and
// metadata.namespace; namespace is omitted when empty.
func minimalObject(obj map[string]any) map[string]any {
	meta := map[string]any{}
	if m, ok := obj["metadata"].(map[string]any); ok {
		for _, k := range []string{"name", "namespace"} {
			if val, ok := m[k]; ok && val != "" {
				meta[k] = val
			}
		}
	}
	return map[string]any{
		"apiVersion": obj["apiVersion"],
		"kind":       obj["kind"],
		"metadata":   meta,
	}
}

// trimNoise removes metadata.managedFields and the last-applied annotation,
// dropping the annotations map when that leaves it empty.
func trimNoise(obj map[string]any) {
	meta, ok := obj["metadata"].(map[string]any)
	if !ok {
		return
	}
	delete(meta, "managedFields")
	if ann := annotations(obj); ann != nil {
		delete(ann, lastAppliedAnnotation)
		if len(ann) == 0 {
			delete(meta, "annotations")
		}
	}
}

// annotations returns obj's metadata.annotations map, or nil when absent.
func annotations(obj map[string]any) map[string]any {
	meta, ok := obj["metadata"].(map[string]any)
	if !ok {
		return nil
	}
	ann, _ := meta["annotations"].(map[string]any)
	return ann
}

// ShapeForDescribe is ShapeObject plus the describe-specific trimming at
// standard. It is the only path describe uses to obtain its object, so
// redaction cannot be skipped: ShapeObject always runs first (Secret
// redaction, then managedFields and last-applied removal) and trimForSummary
// only sees the redacted copy.
//
//	minimal, full: identical to ShapeObject(obj, v)
//	standard:      trimForSummary(ShapeObject(obj, v), isPod(obj)); for a
//	               core v1 Pod spec.volumes becomes one "<name> (<type>)"
//	               string per volume, and for every kind
//	               object.metadata.ownerReferences is dropped (describe keeps
//	               it as the top-level ownerReferences key); full keeps both
//	               byte for byte
//
// The input object is never mutated.
//
// Raises:
//
//	error: obj is nil or lacks kind/apiVersion (as ShapeObject)
func ShapeForDescribe(obj *unstructured.Unstructured, v Verbosity) (map[string]any, error) {
	shaped, err := ShapeObject(obj, v)
	if err != nil {
		return nil, err
	}
	if v != VerbosityStandard {
		return shaped, nil
	}
	return trimForSummary(shaped, isPod(obj)), nil
}

// podContainerKeys lists, per top-level map of a core v1 Pod, the container
// lists that describe renders in its own containerStatuses block.
var podContainerKeys = map[string][]string{
	"spec":   {"containers", "initContainers", "ephemeralContainers"},
	"status": {"containerStatuses", "initContainerStatuses", "ephemeralContainerStatuses"},
}

// describeKeyOrder is the top-level key order of describe at standard and
// minimal: summary, object, ownerReferences, containerStatuses, events.
var describeKeyOrder = []string{"summary", "object", "ownerReferences", "containerStatuses", "events"}

// FormatOrdered marshals a top-level map as YAML with the listed keys first,
// in the given order, followed by any remaining keys sorted alphabetically.
//
// Each key is rendered with FormatValue as its own single-key mapping and the
// fragments are concatenated, so the text of every value is byte-identical to
// what FormatValue produces for the whole map. With an empty order the result
// is byte-identical to FormatValue(doc). Keys of order that are absent from
// doc are skipped. It performs no redaction, like FormatValue.
//
// Raises:
//
//	error: doc is nil
//	error: order contains a duplicate name
//	error: a value is not JSON-marshalable (as FormatValue)
func FormatOrdered(doc map[string]any, order []string) (string, error) {
	if doc == nil {
		return "", fmt.Errorf("document is nil")
	}
	listed := make(map[string]bool, len(order))
	keys := make([]string, 0, len(doc))
	for _, k := range order {
		if listed[k] {
			return "", fmt.Errorf("duplicate key %q in order", k)
		}
		listed[k] = true
		if _, ok := doc[k]; ok {
			keys = append(keys, k)
		}
	}
	rest := make([]string, 0, len(doc))
	for k := range doc {
		if !listed[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	var sb strings.Builder
	for _, k := range append(keys, rest...) {
		fragment, err := FormatValue(map[string]any{k: doc[k]})
		if err != nil {
			return "", err
		}
		sb.WriteString(fragment)
	}
	return sb.String(), nil
}

// trimForSummary returns a trimmed copy of an already redacted and shaped
// object map. It is kind-agnostic, with one stated exception: when pod is true
// (core v1 Pod) it applies two Pod-only steps.
//
// Steps, in order:
//  1. every map-valued key named "annotations" is removed at every depth,
//     including inside lists; a non-map value under that key is kept
//  2. metadata.ownerReferences of the root is removed when it is a list, for
//     every kind (describe renders it as the top-level ownerReferences key); a
//     non-list value is kept
//  3. when pod: spec.containers, spec.initContainers, spec.ephemeralContainers,
//     status.containerStatuses, status.initContainerStatuses and
//     status.ephemeralContainerStatuses are removed (describe renders them in
//     its own containerStatuses block)
//  4. when pod: spec.volumes, when it is a list, is replaced by
//     compactVolumes(spec.volumes)
//  5. the depth cap (see capDepth, MaxDescribeDepth)
//
// The function is idempotent for a fixed pod, does not mutate obj and shares
// no mutable containers with it.
//
// Args:
//
//	obj: redacted and shaped object map; must not be nil
//	pod: true only for core v1 Pod
//
// Returns:
//
//	the trimmed copy
func trimForSummary(obj map[string]any, pod bool) map[string]any {
	out := dropAnnotations(obj).(map[string]any)
	if meta, ok := out["metadata"].(map[string]any); ok {
		if _, isList := meta["ownerReferences"].([]any); isList {
			delete(meta, "ownerReferences")
		}
	}
	if pod {
		for section, keys := range podContainerKeys {
			m, ok := out[section].(map[string]any)
			if !ok {
				continue
			}
			for _, k := range keys {
				delete(m, k)
			}
		}
		if spec, ok := out["spec"].(map[string]any); ok {
			if volumes, isList := spec["volumes"].([]any); isList {
				spec["volumes"] = compactVolumes(volumes)
			}
		}
	}
	return capDepth(out, 0).(map[string]any)
}

// compactVolumes returns one string per volume.
//
// A map element becomes volumeSummary(element). A non-map element (including a
// string produced by an earlier pass) is kept unchanged, which makes the
// function idempotent. The result is never nil; the order of the input is kept.
//
// Args:
//
//	volumes: the value of spec.volumes; may be empty
//
// Returns:
//
//	the compact list
func compactVolumes(volumes []any) []any {
	out := make([]any, len(volumes))
	for i, volume := range volumes {
		if m, ok := volume.(map[string]any); ok {
			out[i] = volumeSummary(m)
			continue
		}
		out[i] = volume
	}
	return out
}

// volumeSummary renders one volume map as "<name> (<types>)", where <types> is
// the sorted list of all keys other than "name" joined with "," (a volume has
// exactly one source key in practice, for example configMap, secret, projected,
// emptyDir, persistentVolumeClaim, hostPath). A volume without a source key
// renders as "<name>"; a volume without a string "name" uses "<unnamed>" as the
// name. It never reads values below the source key, so no source detail (secret
// names, claim names) is shown.
//
// Args:
//
//	volume: one element of spec.volumes
//
// Returns:
//
//	the summary text
func volumeSummary(volume map[string]any) string {
	name, ok := volume["name"].(string)
	if !ok {
		name = "<unnamed>"
	}
	types := make([]string, 0, len(volume))
	for k := range volume {
		if k != "name" {
			types = append(types, k)
		}
	}
	if len(types) == 0 {
		return name
	}
	sort.Strings(types)
	return name + " (" + strings.Join(types, ",") + ")"
}

// dropAnnotations returns a deep copy of value without any map-valued
// "annotations" key at any depth.
func dropAnnotations(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, child := range v {
			if _, isMap := child.(map[string]any); isMap && k == "annotations" {
				continue
			}
			out[k] = dropAnnotations(child)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = dropAnnotations(child)
		}
		return out
	}
	return value
}

// capDepth replaces non-empty maps and lists nested deeper than
// MaxDescribeDepth by "<N fields>" / "<N items>". depth is the number of map
// keys on the path from the root: a map's children are one level deeper, a
// list's elements share the list's depth. Scalars and empty containers are
// kept. Non-empty containers are copied; the input is not modified.
func capDepth(value any, depth int) any {
	switch v := value.(type) {
	case map[string]any:
		if len(v) == 0 {
			return v
		}
		if depth > MaxDescribeDepth {
			return fmt.Sprintf("<%d fields>", len(v))
		}
		out := make(map[string]any, len(v))
		for k, child := range v {
			out[k] = capDepth(child, depth+1)
		}
		return out
	case []any:
		if len(v) == 0 {
			return v
		}
		if depth > MaxDescribeDepth {
			return fmt.Sprintf("<%d items>", len(v))
		}
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = capDepth(child, depth)
		}
		return out
	}
	return value
}
