package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/openapi"
)

// schemaRefPrefix prefixes every in-document schema reference.
const schemaRefPrefix = "#/components/schemas/"

// maxSchemaHops bounds reference and container unwrapping so malformed
// documents cannot loop.
const maxSchemaHops = 32

// ExplainInput is the input of the explain tool.
type ExplainInput struct {
	Verbosity string `json:"verbosity" jsonschema:"Output detail: minimal, standard or full"`
	Resource  string `json:"resource" jsonschema:"Resource: plural, singular, kind, short name, or name.version.group"`
	// FieldPath is a dotted path, e.g. "spec.template.spec.containers".
	// Empty means the resource root.
	FieldPath string `json:"fieldPath,omitempty" jsonschema:"Dotted field path, e.g. spec.containers; omit for the resource root"`
}

// handleExplain looks up the schema through Cluster.OpenAPIV3(): it resolves
// the resource, reads the "api/<v>" or "apis/<group>/<version>" document, finds
// the component schema whose x-kubernetes-group-version-kind matches, then
// follows $ref and FieldPath segments (arrays and maps descend into their
// item/additionalProperties schema). Output is YAML:
//
//	minimal:  group, version, kind, fieldPath, type, and a fields map of name -> type
//	standard: + description of the target and each field, required list
//	full:     standard + nested fields expanded to MaxExplainDepth; a cycle is
//	          rendered as <recursive: Kind>
//
// Raises:
//
//	ErrInvalidVerbosity, ErrUnknownResource, ErrAmbiguousResource: as get
//	ErrFieldNotFound: a FieldPath segment does not exist (lists the siblings)
//	ErrInvalidArgument: FieldPath has an empty segment
//	error: OpenAPI v3 unavailable for the group-version, or no schema for the kind
func (s *server) handleExplain(ctx context.Context, _ *mcp.CallToolRequest, in ExplainInput) (*mcp.CallToolResult, any, error) {
	v, err := ParseVerbosity(in.Verbosity)
	if err != nil {
		return nil, nil, err
	}
	segments, err := splitFieldPath(in.FieldPath)
	if err != nil {
		return nil, nil, err
	}
	res, err := ResolveResource(s.cluster.Discovery(), in.Resource)
	if err != nil {
		return nil, nil, err
	}
	doc, err := loadSchemaDocument(ctx, s.cluster.OpenAPIV3(), res.GVK.GroupVersion())
	if err != nil {
		return nil, nil, err
	}
	root, rootRef, err := doc.findKind(res.GVK)
	if err != nil {
		return nil, nil, err
	}
	target, err := doc.navigate(root, res.GVK.Kind, segments)
	if err != nil {
		return nil, nil, err
	}
	rendered, err := schemaRenderer{doc: doc, v: v}.renderTarget(target, rootRef)
	if err != nil {
		return nil, nil, err
	}
	rendered["group"] = res.GVK.Group
	rendered["version"] = res.GVK.Version
	rendered["kind"] = res.GVK.Kind
	if in.FieldPath != "" {
		rendered["fieldPath"] = in.FieldPath
	}
	out, err := FormatValue(rendered)
	if err != nil {
		return nil, nil, err
	}
	return textResult(out), nil, nil
}

// splitFieldPath splits a dotted path; an empty path yields no segments.
//
// Raises:
//
//	ErrInvalidArgument: a segment is empty (leading, trailing or double dot)
func splitFieldPath(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	segments := strings.Split(path, ".")
	for _, seg := range segments {
		if seg == "" {
			return nil, fmt.Errorf("%w: fieldPath %q has an empty segment", ErrInvalidArgument, path)
		}
	}
	return segments, nil
}

// openAPIPath is the OpenAPI v3 discovery key of a group-version.
func openAPIPath(gv schema.GroupVersion) string {
	if gv.Group == "" {
		return "api/" + gv.Version
	}
	return "apis/" + gv.Group + "/" + gv.Version
}

// loadSchemaDocument fetches and parses the OpenAPI v3 document of gv.
//
// Raises:
//
//	error: paths or schema fetch failed, gv is not served, or the document is malformed
func loadSchemaDocument(ctx context.Context, client openapi.Client, gv schema.GroupVersion) (schemaDoc, error) {
	paths, err := openapi.ToClientWithContext(client).PathsWithContext(ctx)
	if err != nil {
		return schemaDoc{}, fmt.Errorf("fetching OpenAPI v3 paths: %w", err)
	}
	path := openAPIPath(gv)
	entry, ok := paths[path]
	if !ok {
		return schemaDoc{}, fmt.Errorf("OpenAPI v3 document for %q is not served by the cluster (explain requires Kubernetes 1.27 or later)", path)
	}
	data, err := entry.SchemaWithContext(ctx, "application/json")
	if err != nil {
		return schemaDoc{}, fmt.Errorf("fetching OpenAPI v3 schema %q: %w", path, err)
	}
	return parseSchemaDocument(data)
}

// schemaDoc is the components.schemas section of an OpenAPI v3 document.
type schemaDoc struct {
	schemas map[string]map[string]any
}

// parseSchemaDocument decodes the schemas of an OpenAPI v3 JSON document.
func parseSchemaDocument(data []byte) (schemaDoc, error) {
	var raw struct {
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return schemaDoc{}, fmt.Errorf("decoding OpenAPI v3 document: %w", err)
	}
	return schemaDoc{schemas: raw.Components.Schemas}, nil
}

// findKind returns the component schema declared for gvk through
// x-kubernetes-group-version-kind, and its component name.
//
// Raises:
//
//	error: no schema declares gvk
func (d schemaDoc) findKind(gvk schema.GroupVersionKind) (map[string]any, string, error) {
	names := make([]string, 0, len(d.schemas))
	for name := range d.schemas {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		declared, _ := d.schemas[name]["x-kubernetes-group-version-kind"].([]any)
		for _, item := range declared {
			m, _ := item.(map[string]any)
			if m["group"] == gvk.Group && m["version"] == gvk.Version && m["kind"] == gvk.Kind {
				return d.schemas[name], name, nil
			}
		}
	}
	return nil, "", fmt.Errorf("OpenAPI v3 document has no schema for kind %s", gvk)
}

// refName returns the component name referenced by node, directly or through a
// single-element allOf.
func refName(node map[string]any) (string, bool) {
	if ref, ok := node["$ref"].(string); ok {
		return strings.TrimPrefix(ref, schemaRefPrefix), true
	}
	if all, ok := node["allOf"].([]any); ok && len(all) > 0 {
		if first, ok := all[0].(map[string]any); ok {
			return refName(first)
		}
	}
	return "", false
}

// deref follows $ref links until a concrete schema is reached. It returns the
// schema and the name of the last component followed ("" for an inline
// schema). A description on the referencing node overrides the target's.
//
// Raises:
//
//	error: dangling or cyclic reference
func (d schemaDoc) deref(node map[string]any) (map[string]any, string, error) {
	name := ""
	for range maxSchemaHops {
		ref, ok := refName(node)
		if !ok {
			return node, name, nil
		}
		target, found := d.schemas[ref]
		if !found {
			return nil, "", fmt.Errorf("OpenAPI v3 document has a dangling reference to %q", ref)
		}
		if desc, ok := node["description"]; ok {
			target = shallowCopy(target)
			target["description"] = desc
		}
		node, name = target, ref
	}
	return nil, "", fmt.Errorf("OpenAPI v3 document has a reference cycle at %q", name)
}

// shallowCopy copies the top-level keys of m.
func shallowCopy(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, val := range m {
		out[k] = val
	}
	return out
}

// containerElem returns the element schema of an array or map schema, or nil
// for any other schema.
func containerElem(node map[string]any) map[string]any {
	if node["type"] == "array" {
		items, _ := node["items"].(map[string]any)
		return items
	}
	if _, hasProps := node["properties"]; !hasProps {
		elem, _ := node["additionalProperties"].(map[string]any)
		return elem
	}
	return nil
}

// unwrap descends through array and map schemas to the element schema that
// carries the fields. It returns that schema and its component name.
func (d schemaDoc) unwrap(node map[string]any) (map[string]any, string, error) {
	for range maxSchemaHops {
		resolved, name, err := d.deref(node)
		if err != nil {
			return nil, "", err
		}
		elem := containerElem(resolved)
		if elem == nil {
			return resolved, name, nil
		}
		node = elem
	}
	return nil, "", fmt.Errorf("OpenAPI v3 document nests arrays or maps too deeply")
}

// properties returns the field schemas of an element schema.
func properties(elem map[string]any) map[string]map[string]any {
	raw, _ := elem["properties"].(map[string]any)
	out := make(map[string]map[string]any, len(raw))
	for name, p := range raw {
		if m, ok := p.(map[string]any); ok {
			out[name] = m
		}
	}
	return out
}

// sortedKeys returns the keys of m in ascending order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// navigate follows segments from root and returns the schema of the field they
// address; no segments returns root.
//
// Raises:
//
//	ErrFieldNotFound: a segment is not a field of its parent (message lists siblings)
func (d schemaDoc) navigate(root map[string]any, kind string, segments []string) (map[string]any, error) {
	cur := root
	for i, seg := range segments {
		elem, _, err := d.unwrap(cur)
		if err != nil {
			return nil, err
		}
		props := properties(elem)
		child, ok := props[seg]
		if !ok {
			under := kind
			if i > 0 {
				under = strings.Join(segments[:i], ".")
			}
			return nil, fmt.Errorf("%w: %q not found under %s; available fields: %s",
				ErrFieldNotFound, seg, under, strings.Join(sortedKeys(props), ", "))
		}
		cur = child
	}
	return cur, nil
}

// intOrStringType is the type name explain reports for a schema that accepts
// an integer or a string.
const intOrStringType = "int-or-string"

// isIntOrString reports whether a dereferenced schema is int-or-string: it
// has "x-kubernetes-int-or-string" set to true or "format" equal to
// "int-or-string".
func isIntOrString(resolved map[string]any) bool {
	return resolved["x-kubernetes-int-or-string"] == true || resolved["format"] == intOrStringType
}

// typeName renders the type of a schema: scalars by name, "[]T" for arrays,
// "map[string]T" for maps, "int-or-string" for a schema that accepts an
// integer or a string, and "object" for structured or untyped schemas.
//
// An int-or-string schema is detected before the "type" lookup, so it wins over
// a declared type, and array and map elements follow the same rule.
//
// Raises:
//
//	error: a $ref in node cannot be resolved
func (d schemaDoc) typeName(node map[string]any) (string, error) {
	resolved, _, err := d.deref(node)
	if err != nil {
		return "", err
	}
	if isIntOrString(resolved) {
		return intOrStringType, nil
	}
	if elem := containerElem(resolved); elem != nil {
		inner, err := d.typeName(elem)
		if err != nil {
			return "", err
		}
		if resolved["type"] == "array" {
			return "[]" + inner, nil
		}
		return "map[string]" + inner, nil
	}
	if t, ok := resolved["type"].(string); ok && t != "" {
		return t, nil
	}
	return "object", nil
}

// schemaRenderer turns schemas into YAML-ready values for one verbosity.
type schemaRenderer struct {
	doc schemaDoc
	v   Verbosity
}

// renderTarget renders the explained schema: type, description and required
// (standard and up) and its fields. rootRef is the component name of the
// schema the path started from; it seeds cycle detection.
func (r schemaRenderer) renderTarget(target map[string]any, rootRef string) (map[string]any, error) {
	out, err := r.summary(target)
	if err != nil {
		return nil, err
	}
	elem, ref, err := r.doc.unwrap(target)
	if err != nil {
		return nil, err
	}
	fields, err := r.expand(elem, ref, 1, []string{rootRef})
	if err != nil {
		return nil, err
	}
	if fields != nil {
		out["fields"] = fields
	}
	return out, nil
}

// summary renders type, description and required of a schema.
func (r schemaRenderer) summary(node map[string]any) (map[string]any, error) {
	typ, err := r.doc.typeName(node)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"type": typ}
	if r.v == VerbosityMinimal {
		return out, nil
	}
	resolved, _, err := r.doc.deref(node)
	if err != nil {
		return nil, err
	}
	if desc, ok := resolved["description"].(string); ok && desc != "" {
		out["description"] = desc
	}
	elem, _, err := r.doc.unwrap(node)
	if err != nil {
		return nil, err
	}
	if req := requiredFields(elem); len(req) > 0 {
		out["required"] = req
	}
	return out, nil
}

// requiredFields returns the sorted required field names of a schema.
func requiredFields(elem map[string]any) []string {
	raw, _ := elem["required"].([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if name, ok := item.(string); ok {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// expand renders the fields of elem, or nil when it has none. stack holds the
// component names being expanded; re-entering one yields <recursive: Name>,
// and exceeding MaxExplainDepth yields a truncation marker.
func (r schemaRenderer) expand(elem map[string]any, ref string, depth int, stack []string) (any, error) {
	props := properties(elem)
	if len(props) == 0 {
		return nil, nil
	}
	if ref != "" {
		for _, name := range stack {
			if name == ref {
				return "<recursive: " + shortName(ref) + ">", nil
			}
		}
		stack = append(stack[:len(stack):len(stack)], ref)
	}
	if depth > MaxExplainDepth {
		return fmt.Sprintf("<truncated: depth limit %d>", MaxExplainDepth), nil
	}
	fields := make(map[string]any, len(props))
	for _, name := range sortedKeys(props) {
		entry, err := r.fieldEntry(props[name], depth, stack)
		if err != nil {
			return nil, err
		}
		fields[name] = entry
	}
	return fields, nil
}

// fieldEntry renders one field: its type at minimal, type and description at
// standard, and the recursive expansion at full.
func (r schemaRenderer) fieldEntry(node map[string]any, depth int, stack []string) (any, error) {
	if r.v == VerbosityMinimal {
		return r.doc.typeName(node)
	}
	out, err := r.summary(node)
	if err != nil {
		return nil, err
	}
	if r.v != VerbosityFull {
		delete(out, "required")
		return out, nil
	}
	elem, ref, err := r.doc.unwrap(node)
	if err != nil {
		return nil, err
	}
	nested, err := r.expand(elem, ref, depth+1, stack)
	if err != nil {
		return nil, err
	}
	if nested != nil {
		out["fields"] = nested
	}
	return out, nil
}

// shortName returns the last dotted segment of a component name, e.g.
// "io.k8s.api.apps.v1.Deployment" -> "Deployment".
func shortName(component string) string {
	if i := strings.LastIndex(component, "."); i >= 0 {
		return component[i+1:]
	}
	return component
}
