package k8s

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"
)

type explainSuite struct{ suite.Suite }

func TestExplain(t *testing.T) { suite.Run(t, new(explainSuite)) }

func (s *explainSuite) cluster() *fakeCluster {
	c := newGetCluster(nil)
	c.openapi = newOpenAPI(map[string]string{"apis/apps/v1": deploymentDoc, "apis/example.com/v1": widgetDoc})
	return c
}

func (s *explainSuite) explain(c Cluster, in ExplainInput) (map[string]any, error) {
	res, _, err := (&server{cluster: c}).handleExplain(context.Background(), nil, in)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	s.Require().NoError(yaml.Unmarshal([]byte(resultText(s.T(), res, 0)), &doc))
	return doc, nil
}

func (s *explainSuite) TestRootMinimal() {
	doc, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deployments"})
	s.Require().NoError(err)
	s.Equal("apps", doc["group"])
	s.Equal("v1", doc["version"])
	s.Equal("Deployment", doc["kind"])
	s.NotContains(doc, "fieldPath")
	s.NotContains(doc, "description")
	s.NotContains(doc, "required")
	s.Equal(map[string]any{"apiVersion": "string", "kind": "string", "metadata": "object", "spec": "object"}, doc["fields"])
}

func (s *explainSuite) TestRootStandardHasDescriptionsAndRequired() {
	doc, err := s.explain(s.cluster(), ExplainInput{Verbosity: "standard", Resource: "deploy"})
	s.Require().NoError(err)
	s.Equal("Deployment enables declarative updates.", doc["description"])
	s.Equal([]any{"spec"}, doc["required"])
	fields := doc["fields"].(map[string]any)
	s.Equal("Standard metadata.", fields["metadata"].(map[string]any)["description"], "field description overrides the referenced type's")
	s.Equal("Spec of a Deployment.", fields["spec"].(map[string]any)["description"])
	s.NotContains(fields["spec"], "fields", "standard does not recurse")
}

func (s *explainSuite) TestNestedPathObject() {
	doc, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deployments", FieldPath: "spec.strategy"})
	s.Require().NoError(err)
	s.Equal("spec.strategy", doc["fieldPath"])
	s.Equal("object", doc["type"])
	s.Equal(map[string]any{"rollingUpdate": "object", "type": "string"}, doc["fields"])
}

func (s *explainSuite) TestIntOrStringBuiltIn() {
	path := "spec.strategy.rollingUpdate"
	doc, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deployments", FieldPath: path})
	s.Require().NoError(err)
	s.Equal("object", doc["type"])
	s.Equal(map[string]any{"maxSurge": "int-or-string", "maxUnavailable": "int-or-string"}, doc["fields"])

	doc, err = s.explain(s.cluster(), ExplainInput{Verbosity: "standard", Resource: "deployments", FieldPath: path})
	s.Require().NoError(err)
	surge := doc["fields"].(map[string]any)["maxSurge"].(map[string]any)
	s.Equal("int-or-string", surge["type"])
	s.Equal("The maximum number of pods above the desired number.", surge["description"])

	doc, err = s.explain(s.cluster(), ExplainInput{Verbosity: "full", Resource: "deployments", FieldPath: path})
	s.Require().NoError(err)
	for _, name := range []string{"maxSurge", "maxUnavailable"} {
		field := doc["fields"].(map[string]any)[name].(map[string]any)
		s.Equal("int-or-string", field["type"], name)
		s.NotContains(field, "fields", name)
	}

	doc, err = s.explain(s.cluster(), ExplainInput{Verbosity: "standard", Resource: "deployments", FieldPath: path + ".maxSurge"})
	s.Require().NoError(err)
	s.Equal("int-or-string", doc["type"])
}

func (s *explainSuite) TestIntOrStringCRDAndContainers() {
	const properties = `{
	 "port": {"x-kubernetes-int-or-string": true, "anyOf": [{"type": "integer"}, {"type": "string"}]},
	 "ports": {"type": "array", "items": {"x-kubernetes-int-or-string": true, "anyOf": [{"type": "integer"}, {"type": "string"}]}},
	 "byName": {"type": "object", "additionalProperties": {"format": "int-or-string", "oneOf": [{"type": "integer"}, {"type": "string"}]}},
	 "declared": {"type": "string", "format": "int-or-string"},
	 "notSet": {"type": "string", "x-kubernetes-int-or-string": false},
	 "count": {"type": "integer"}, "name": {"type": "string"}, "obj": {"type": "object"}, "free": {}
	}`
	for _, v := range []string{"minimal", "standard", "full"} {
		doc, err := s.explainDoc(properties, ExplainInput{Verbosity: v})
		s.Require().NoError(err, v)
		types := map[string]any{}
		for name, f := range doc["fields"].(map[string]any) {
			if m, ok := f.(map[string]any); ok {
				f = m["type"]
			}
			types[name] = f
		}
		s.Equal(map[string]any{
			"port": "int-or-string", "ports": "[]int-or-string", "byName": "map[string]int-or-string",
			"declared": "int-or-string", "notSet": "string",
			"count": "integer", "name": "string", "obj": "object", "free": "object",
		}, types, v)
	}
}

func (s *explainSuite) TestNestedPathArray() {
	doc, err := s.explain(s.cluster(), ExplainInput{Verbosity: "standard", Resource: "deployments", FieldPath: "spec.template.spec.containers"})
	s.Require().NoError(err)
	s.Equal("[]object", doc["type"])
	s.Equal([]any{"name"}, doc["required"])
	s.Equal("Container name.", doc["fields"].(map[string]any)["name"].(map[string]any)["description"])
}

func (s *explainSuite) TestNestedPathMap() {
	doc, err := s.explain(s.cluster(), ExplainInput{Verbosity: "standard", Resource: "deployments", FieldPath: "metadata.labels"})
	s.Require().NoError(err)
	s.Equal("map[string]string", doc["type"])
	s.Equal("Labels.", doc["description"])
	s.NotContains(doc, "fields")
}

func (s *explainSuite) TestPathThroughArrayElement() {
	doc, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deployments", FieldPath: "spec.template.spec.containers.image"})
	s.Require().NoError(err)
	s.Equal("string", doc["type"])
}

func (s *explainSuite) TestFullExpandsRecursively() {
	doc, err := s.explain(s.cluster(), ExplainInput{Verbosity: "full", Resource: "deployments", FieldPath: "spec"})
	s.Require().NoError(err)
	containers := doc["fields"].(map[string]any)["template"].(map[string]any)["fields"].(map[string]any)["spec"].(map[string]any)["fields"].(map[string]any)["containers"].(map[string]any)
	s.Equal("[]object", containers["type"])
	s.Equal("string", containers["fields"].(map[string]any)["image"].(map[string]any)["type"])
}

func (s *explainSuite) TestFullRendersCycle() {
	doc, err := s.explain(s.cluster(), ExplainInput{Verbosity: "full", Resource: "widgets", FieldPath: "spec"})
	s.Require().NoError(err)
	children := doc["fields"].(map[string]any)["children"].(map[string]any)
	s.Equal("<recursive: Node>", children["fields"])
}

func (s *explainSuite) TestCRDRootMinimal() {
	doc, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "widgets"})
	s.Require().NoError(err)
	s.Equal("example.com", doc["group"])
	s.Equal(map[string]any{"spec": "object"}, doc["fields"])
}

func (s *explainSuite) TestFullHonorsMaxDepth() {
	c := s.cluster()
	c.openapi = newOpenAPI(map[string]string{"apis/example.com/v1": chainDoc()})
	doc, err := s.explain(c, ExplainInput{Verbosity: "full", Resource: "widgets"})
	s.Require().NoError(err)
	cur := doc
	for i := 0; i < MaxExplainDepth; i++ {
		cur = cur["fields"].(map[string]any)["next"].(map[string]any)
	}
	s.Contains(cur["fields"], "truncated: depth limit")
}

func (s *explainSuite) TestUnknownFieldListsSiblings() {
	_, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deployments", FieldPath: "spec.strategy.nope"})
	s.ErrorIs(err, ErrFieldNotFound)
	s.Contains(err.Error(), `"nope" not found under spec.strategy`)
	s.Contains(err.Error(), "rollingUpdate, type")

	_, err = s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deployments", FieldPath: "nope"})
	s.ErrorIs(err, ErrFieldNotFound)
	s.Contains(err.Error(), "under Deployment")
}

func (s *explainSuite) TestInvalidFieldPath() {
	for _, p := range []string{".spec", "spec..strategy", "spec."} {
		_, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deployments", FieldPath: p})
		s.ErrorIs(err, ErrInvalidArgument, p)
	}
}

func (s *explainSuite) TestOpenAPIFailures() {
	c := s.cluster()
	c.openapi = newOpenAPI(map[string]string{"api/v1": "{}"})
	_, err := s.explain(c, ExplainInput{Verbosity: "minimal", Resource: "deployments"})
	s.ErrorContains(err, "apis/apps/v1")

	c.openapi = newOpenAPI(map[string]string{"apis/apps/v1": `{"components":{"schemas":{}}}`})
	_, err = s.explain(c, ExplainInput{Verbosity: "minimal", Resource: "deployments"})
	s.ErrorContains(err, "no schema for kind")

	boom := errors.New("boom")
	c.openapi = &fakeOpenAPI{pathsErr: boom}
	_, err = s.explain(c, ExplainInput{Verbosity: "minimal", Resource: "deployments"})
	s.ErrorIs(err, boom)

	c.openapi = &fakeOpenAPI{docs: map[string]fakeGroupVersion{"apis/apps/v1": {err: boom}}}
	_, err = s.explain(c, ExplainInput{Verbosity: "minimal", Resource: "deployments"})
	s.ErrorIs(err, boom)

	c.openapi = newOpenAPI(map[string]string{"apis/apps/v1": "not json"})
	_, err = s.explain(c, ExplainInput{Verbosity: "minimal", Resource: "deployments"})
	s.ErrorContains(err, "decoding OpenAPI")
}

func (s *explainSuite) TestMalformedReferences() {
	dangling := `{"components":{"schemas":{"A":{"type":"object","properties":{"x":{"$ref":"#/components/schemas/Missing"}},
	 "x-kubernetes-group-version-kind":[{"group":"apps","kind":"Deployment","version":"v1"}]}}}}`
	cycle := `{"components":{"schemas":{"A":{"$ref":"#/components/schemas/B",
	 "x-kubernetes-group-version-kind":[{"group":"apps","kind":"Deployment","version":"v1"}]},"B":{"$ref":"#/components/schemas/A"}}}}`
	for doc, want := range map[string]string{dangling: "dangling reference", cycle: "reference cycle"} {
		c := s.cluster()
		c.openapi = newOpenAPI(map[string]string{"apis/apps/v1": doc})
		_, err := s.explain(c, ExplainInput{Verbosity: "standard", Resource: "deployments"})
		s.ErrorContains(err, want)
	}
}

func (s *explainSuite) TestResolveAndVerbosityErrors() {
	_, err := s.explain(s.cluster(), ExplainInput{Verbosity: "x", Resource: "deployments"})
	s.ErrorIs(err, ErrInvalidVerbosity)
	_, err = s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "nope"})
	s.ErrorIs(err, ErrUnknownResource)
	_, err = s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "gizmos"})
	s.ErrorIs(err, ErrAmbiguousResource)
}

func (s *explainSuite) TestOpenAPIPath() {
	s.Equal("api/v1", openAPIPath(schema.GroupVersion{Version: "v1"}))
	s.Equal("apis/apps/v1", openAPIPath(schema.GroupVersion{Group: "apps", Version: "v1"}))
}

func (s *explainSuite) TestShortName() {
	s.Equal("Deployment", shortName("io.k8s.api.apps.v1.Deployment"))
	s.Equal("Plain", shortName("Plain"))
}

// brokenDoc is an example.com/v1 document whose Widget has the given
// properties (a JSON object body); "#/components/schemas/Missing" is absent.
func brokenDoc(properties string) string {
	return `{"components": {"schemas": {"Widget": {"type": "object", "properties": ` + properties + `,
	 "x-kubernetes-group-version-kind": [{"group": "example.com", "kind": "Widget", "version": "v1"}]}}}}`
}

const (
	danglingRef   = `{"$ref": "#/components/schemas/Missing"}`
	danglingArray = `{"type": "array", "items": {"$ref": "#/components/schemas/Missing"}}`
)

func (s *explainSuite) explainDoc(properties string, in ExplainInput) (map[string]any, error) {
	c := newGetCluster(nil)
	c.openapi = newOpenAPI(map[string]string{"apis/example.com/v1": brokenDoc(properties)})
	in.Resource = "widgets"
	return s.explain(c, in)
}

func (s *explainSuite) TestUntypedSchemaIsObject() {
	doc, err := s.explainDoc(`{"free": {}}`, ExplainInput{Verbosity: "minimal"})
	s.Require().NoError(err)
	s.Equal(map[string]any{"free": "object"}, doc["fields"])
}

func (s *explainSuite) TestDanglingReferencesAreErrors() {
	cases := map[string]struct {
		properties string
		in         ExplainInput
	}{
		"field type":           {`{"f": ` + danglingRef + `}`, ExplainInput{Verbosity: "minimal"}},
		"array element type":   {`{"f": ` + danglingArray + `}`, ExplainInput{Verbosity: "minimal"}},
		"path target":          {`{"f": ` + danglingRef + `}`, ExplainInput{Verbosity: "minimal", FieldPath: "f"}},
		"path through array":   {`{"f": ` + danglingArray + `}`, ExplainInput{Verbosity: "minimal", FieldPath: "f.x"}},
		"summary standard":     {`{"f": ` + danglingRef + `}`, ExplainInput{Verbosity: "standard"}},
		"summary array":        {`{"f": ` + danglingArray + `}`, ExplainInput{Verbosity: "standard"}},
		"full expansion":       {`{"f": ` + danglingRef + `}`, ExplainInput{Verbosity: "full"}},
		"full expansion array": {`{"f": ` + danglingArray + `}`, ExplainInput{Verbosity: "full"}},
	}
	for name, tc := range cases {
		_, err := s.explainDoc(tc.properties, tc.in)
		s.ErrorContains(err, "dangling reference", name)
	}
}

func (s *explainSuite) TestReferenceCycleIsError() {
	doc := `{"components": {"schemas": {"Widget": {"type": "object", "properties": {"f": {"$ref": "#/components/schemas/A"}},
	 "x-kubernetes-group-version-kind": [{"group": "example.com", "kind": "Widget", "version": "v1"}]},
	 "A": {"$ref": "#/components/schemas/B"}, "B": {"$ref": "#/components/schemas/A"}}}}`
	c := newGetCluster(nil)
	c.openapi = newOpenAPI(map[string]string{"apis/example.com/v1": doc})
	_, err := s.explain(c, ExplainInput{Verbosity: "minimal", Resource: "widgets"})
	s.ErrorContains(err, "reference cycle")
}

func (s *explainSuite) TestPropertyCases() { runPropertyCases(s.T(), explainPropertyCases()) }

// explainPropertyCases returns the behavior cases of every explain input property.
func explainPropertyCases() []propertyCase {
	reject := func(property, scenario string, want error, in ExplainInput) propertyCase {
		return rejectionCaseOf(ToolExplain, property, scenario, func(t *testing.T) {
			s := suiteFor(t, &explainSuite{})
			_, err := s.explain(s.cluster(), in)
			s.ErrorIs(err, want)
		})
	}
	return []propertyCase{
		effectCaseOf(ToolExplain, "verbosity", "field map is type-only, with descriptions, expanded", func(t *testing.T) {
			s := suiteFor(t, &explainSuite{})
			doc := func(v string) map[string]any {
				d, err := s.explain(s.cluster(), ExplainInput{Verbosity: v, Resource: "deployments"})
				s.Require().NoError(err)
				return d["fields"].(map[string]any)
			}
			s.Equal("object", doc("minimal")["spec"])
			s.Contains(doc("standard")["spec"], "description")
			s.NotContains(doc("standard")["spec"], "fields")
			s.Contains(doc("full")["spec"], "fields")
		}),
		reject("verbosity", "unknown value", ErrInvalidVerbosity, ExplainInput{Verbosity: "loud", Resource: "deployments"}),
		reject("verbosity", "empty value", ErrInvalidVerbosity, ExplainInput{Resource: "deployments"}),
		effectCaseOf(ToolExplain, "resource", "plural and short name explain the same kind", func(t *testing.T) {
			s := suiteFor(t, &explainSuite{})
			plural, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deployments"})
			s.Require().NoError(err)
			short, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deploy"})
			s.Require().NoError(err)
			s.Equal("Deployment", plural["kind"])
			s.Equal(plural, short)
		}),
		reject("resource", "empty", ErrInvalidArgument, ExplainInput{Verbosity: "minimal"}),
		reject("resource", "unknown", ErrUnknownResource, ExplainInput{Verbosity: "minimal", Resource: "gadgets"}),
		effectCaseOf(ToolExplain, "fieldPath", "changes the explained node", func(t *testing.T) {
			s := suiteFor(t, &explainSuite{})
			root, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deployments"})
			s.Require().NoError(err)
			s.NotContains(root, "fieldPath")
			nested, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deployments", FieldPath: "spec.strategy"})
			s.Require().NoError(err)
			s.Equal("spec.strategy", nested["fieldPath"])
			s.NotEqual(root["fields"], nested["fields"])
		}),
		reject("fieldPath", "empty segment in the middle", ErrInvalidArgument, ExplainInput{Verbosity: "minimal", Resource: "deployments", FieldPath: "spec..strategy"}),
		reject("fieldPath", "leading dot", ErrInvalidArgument, ExplainInput{Verbosity: "minimal", Resource: "deployments", FieldPath: ".spec"}),
		reject("fieldPath", "trailing dot", ErrInvalidArgument, ExplainInput{Verbosity: "minimal", Resource: "deployments", FieldPath: "spec."}),
		rejectionCaseOf(ToolExplain, "fieldPath", "missing field lists the siblings", func(t *testing.T) {
			s := suiteFor(t, &explainSuite{})
			_, err := s.explain(s.cluster(), ExplainInput{Verbosity: "minimal", Resource: "deployments", FieldPath: "spec.strategy.nope"})
			s.ErrorIs(err, ErrFieldNotFound)
			s.ErrorContains(err, "rollingUpdate, type")
		}),
	}
}
