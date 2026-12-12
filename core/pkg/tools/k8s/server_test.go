package k8s

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/aqua777/mcp-servers/common"
	rt "github.com/aqua777/mcp-servers/core/pkg/runtime"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type serverSuite struct{ suite.Suite }

func TestServerSuite(t *testing.T) { suite.Run(t, new(serverSuite)) }

func (s *serverSuite) TestNewServerRejectsBadOptions() {
	for _, opts := range []any{nil, "kubeconfig", &Options{}} {
		srv, err := NewServer(context.Background(), opts)
		s.Nil(srv)
		s.Require().Error(err)
		s.Contains(err.Error(), "expected k8s.Options")
	}
	_, err := NewServer(context.Background(), "x")
	s.Contains(err.Error(), "string")
}

func (s *serverSuite) TestNewServerPropagatesClusterError() {
	_, err := NewServer(context.Background(), Options{Kubeconfig: "/nonexistent/kubeconfig"})
	s.ErrorIs(err, ErrKubeconfig)
}

func (s *serverSuite) TestNewServerWithValidOptions() {
	api := newDiscoveryServer(s.T())
	path := writeFile(s.T(), "kubeconfig", kubeconfigYAML(api.URL, api.URL, "dev"))

	srv, err := NewServer(context.Background(), Options{Kubeconfig: path})
	s.Require().NoError(err)
	s.ElementsMatch([]string{ToolGet, ToolDescribe, ToolExplain, ToolAPIResource, ToolAPIVersions, ToolLogs, ToolTop}, toolNames(s.T(), connectClient(s.T(), srv)))
}

func (s *serverSuite) TestRegisteredInRuntime() {
	s.Panics(func() {
		rt.Register(common.MCP_K8s, func(context.Context, any) (*mcp.Server, error) { return nil, nil })
	}, "k8s package init must have registered %q", common.MCP_K8s)
}

func (s *serverSuite) TestNewServerWithClusterNil() {
	srv, err := NewServerWithCluster(nil)
	s.Nil(srv)
	s.Error(err)
}

func (s *serverSuite) TestNewServerWithClusterListsTools() {
	srv, err := NewServerWithCluster(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)))
	s.Require().NoError(err)
	s.ElementsMatch([]string{ToolGet, ToolDescribe, ToolExplain, ToolAPIResource, ToolAPIVersions, ToolLogs, ToolTop}, toolNames(s.T(), connectClient(s.T(), srv)))
}

func (s *serverSuite) TestAPIVersionsSchemaRequiresVerbosity() {
	srv, err := NewServerWithCluster(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)))
	s.Require().NoError(err)
	res, err := connectClient(s.T(), srv).ListTools(context.Background(), nil)
	s.Require().NoError(err)
	s.Require().Len(res.Tools, 7)
	for _, tool := range res.Tools {
		schema, ok := tool.InputSchema.(map[string]any)
		s.Require().True(ok)
		s.Contains(schema["required"], "verbosity", tool.Name)
	}
}

func (s *serverSuite) TestTopDescriptionAndSortBySchema() {
	srv, err := NewServerWithCluster(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)))
	s.Require().NoError(err)
	res, err := connectClient(s.T(), srv).ListTools(context.Background(), nil)
	s.Require().NoError(err)
	for _, tool := range res.Tools {
		if tool.Name != ToolTop {
			continue
		}
		s.Equal("Show node or pod CPU and memory usage (kubectl top) from metrics.k8s.io as TSV. Memory is shown in Mi/Gi at standard; nodes include CPU% and MEMORY% of allocatable. Lists are ordered by sortBy: cpu (default, highest first), memory (highest first) or name. Pod lists return at most 100 pods and node lists at most 1000, with a truncation warning; limit asks for fewer. name addresses one node or one pod (pods also need namespace).", tool.Description)
		schema, ok := tool.InputSchema.(map[string]any)
		s.Require().True(ok)
		props, ok := schema["properties"].(map[string]any)
		s.Require().True(ok)
		sortBy, ok := props["sortBy"].(map[string]any)
		s.Require().True(ok, "sortBy property missing")
		s.Equal("Sort order: cpu (default), memory or name (lists only); cpu and memory list the highest first", sortBy["description"])
		limit, ok := props["limit"].(map[string]any)
		s.Require().True(ok, "limit property missing")
		s.Equal("Max pods or nodes (list only); pods at most 100, nodes at most 1000", limit["description"])
		s.Equal("integer", limit["type"])
		return
	}
	s.Fail("top tool not listed")
}

func (s *serverSuite) TestTextResultAppendsWarnings() {
	res := textResult("payload", "  first ", "second")
	s.Require().Len(res.Content, 3)
	s.Equal("payload", resultText(s.T(), res, 0))
	s.Equal("# warning: first", resultText(s.T(), res, 1))
	s.Equal("# warning: second", resultText(s.T(), res, 2))
}

// toolInputTypes maps every tool name to the zero value of its input struct.
var toolInputTypes = map[string]any{
	ToolGet:         GetInput{},
	ToolDescribe:    DescribeInput{},
	ToolLogs:        LogsInput{},
	ToolExplain:     ExplainInput{},
	ToolTop:         TopInput{},
	ToolAPIResource: APIResourcesInput{},
	ToolAPIVersions: APIVersionsInput{},
}

// expectedToolSchemas pins, per tool, the sorted property names and the sorted
// required names exactly as a client sees them. Changing a tool input means
// editing this table in the same change; that edit is the point of the test.
var expectedToolSchemas = map[string]struct{ Properties, Required []string }{
	ToolGet: {
		Properties: []string{"allNamespaces", "fieldSelector", "labelSelector", "limit", "name", "namespace", "resource", "verbosity"},
		Required:   []string{"resource", "verbosity"},
	},
	ToolDescribe: {
		Properties: []string{"name", "namespace", "resource", "verbosity"},
		Required:   []string{"name", "resource", "verbosity"},
	},
	ToolLogs: {
		Properties: []string{"container", "namespace", "pod", "previous", "sinceSeconds", "tailLines", "timestamps", "verbosity"},
		Required:   []string{"namespace", "pod", "verbosity"},
	},
	ToolTop: {
		Properties: []string{"allNamespaces", "labelSelector", "limit", "name", "namespace", "resource", "sortBy", "verbosity"},
		Required:   []string{"resource", "verbosity"},
	},
	ToolExplain: {
		Properties: []string{"fieldPath", "resource", "verbosity"},
		Required:   []string{"resource", "verbosity"},
	},
	ToolAPIResource: {
		Properties: []string{"apiGroup", "namespaced", "verbosity", "verbs"},
		Required:   []string{"verbosity"},
	},
	ToolAPIVersions: {
		Properties: []string{"verbosity"},
		Required:   []string{"verbosity"},
	},
}

// descriptionPhrases pins, per tool, the phrases its description must contain,
// one per behavior introduced by the previous sprint or this one.
var descriptionPhrases = map[string][]string{
	ToolGet:         {"repeated events are collapsed", "at most 1000 rows", "truncation warning", "limit apply to lists only"},
	ToolDescribe:    {"summary", "complete object", "one short entry per container", "volumes listed by name and type", "collapsed into counts", "Mi/Gi or cores"},
	ToolLogs:        {"at most 1 MiB", "container is required", "empty result carries a warning", "not redacted"},
	ToolTop:         {"Mi/Gi", "CPU% and MEMORY%", "cpu (default", "at most 100 pods", "limit", "truncation warning"},
	ToolExplain:     {"OpenAPI v3", "1.27", "depth 10"},
	ToolAPIResource: {"NAME, SHORTNAMES, APIVERSION, NAMESPACED, KIND", "adds VERBS and CATEGORIES", "verbs filter works at every verbosity", "core group is listed only when apiGroup is omitted", "discovery failed for some groups"},
	ToolAPIVersions: {"TSV"},
}

// literalPropertyTexts are the property descriptions of the alignment audit
// (F1, F2, F4, F5), keyed by tool and property.
var literalPropertyTexts = map[string]map[string]string{
	ToolTop: {
		"resource":  "nodes or pods (singular accepted)",
		"name":      "Single node, or pod (needs namespace); omit to list; not with labelSelector, allNamespaces, sortBy or limit",
		"namespace": "Namespace (pods only; required with name, or use allNamespaces for a list)",
		"sortBy":    "Sort order: cpu (default), memory or name (lists only); cpu and memory list the highest first",
		"limit":     "Max pods or nodes (list only); pods at most 100, nodes at most 1000",
	},
	ToolGet: {
		"namespace": "Namespace (required for namespaced resources unless allNamespaces is set; must be empty for cluster-scoped)",
		"limit":     "Max rows (list only), at most 1000; omit for no caller limit",
	},
	ToolDescribe: {
		"namespace": "Namespace (required for namespaced resources; must be empty for cluster-scoped)",
	},
	ToolLogs: {
		"tailLines":    "Only the last N lines (N >= 0; omit for all)",
		"sinceSeconds": "Only logs newer than N seconds (N >= 0; omit for all)",
	},
	ToolAPIResource: {
		"apiGroup": "Only resources in this API group (e.g. apps); omit for all groups, including core (the core group cannot be selected)",
		"verbs":    "Only resources supporting all of these verbs (e.g. list, delete); entries must not be empty",
	},
}

// caseKind says what a propertyCase proves.
type caseKind int

const (
	// effectCase proves the property changes the result (or what is sent to the
	// API) compared with the property unset.
	effectCase caseKind = iota
	// rejectionCase proves a documented restriction: the call fails with the
	// documented error type (ErrorIs) before any API call where the contract says so.
	rejectionCase
)

// propertyCase is one behavior case of one input property of one tool. Cases
// live next to each tool's tests and run inside that tool's suite.
type propertyCase struct {
	tool     string
	property string // json name of the input property
	scenario string // one-line description, shown as the subtest name
	kind     caseKind
	run      func(t *testing.T)
}

// allPropertyCases concatenates the case lists of the seven tools.
func allPropertyCases() []propertyCase {
	var all []propertyCase
	for _, cases := range [][]propertyCase{
		getPropertyCases(), describePropertyCases(), logsPropertyCases(), topPropertyCases(),
		explainPropertyCases(), apiResourcesPropertyCases(), apiVersionsPropertyCases(),
	} {
		all = append(all, cases...)
	}
	return all
}

// runPropertyCases runs each case as a subtest named after its scenario.
func runPropertyCases(t *testing.T, cases []propertyCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.property+": "+c.scenario, c.run)
	}
}

// restriction is one row of the documented-restriction table: every listed
// property of every listed tool needs a rejectionCase.
type restriction struct {
	tools      []string
	properties []string
}

// restrictedProperties is the restriction table of the audit.
var restrictedProperties = []restriction{
	{sortedToolNames(), []string{"verbosity"}},
	{[]string{ToolGet, ToolDescribe, ToolExplain, ToolTop}, []string{"resource"}},
	{[]string{ToolGet}, []string{"name"}},
	{[]string{ToolGet}, []string{"namespace"}},
	{[]string{ToolGet}, []string{"allNamespaces"}},
	{[]string{ToolGet}, []string{"limit"}},
	{[]string{ToolGet}, []string{"labelSelector", "fieldSelector"}},
	{[]string{ToolDescribe}, []string{"name"}},
	{[]string{ToolDescribe}, []string{"namespace"}},
	{[]string{ToolLogs}, []string{"namespace", "pod"}},
	{[]string{ToolLogs}, []string{"container"}},
	{[]string{ToolLogs}, []string{"tailLines", "sinceSeconds"}},
	{[]string{ToolTop}, []string{"name"}},
	{[]string{ToolTop}, []string{"namespace"}},
	{[]string{ToolTop}, []string{"sortBy"}},
	{[]string{ToolTop}, []string{"limit"}},
	{[]string{ToolExplain}, []string{"fieldPath"}},
	{[]string{ToolAPIResource}, []string{"verbs"}},
}

func sortedToolNames() []string { return sortedKeys(toolInputTypes) }

// effectCaseOf and rejectionCaseOf build the two kinds of propertyCase.
func effectCaseOf(tool, property, scenario string, run func(t *testing.T)) propertyCase {
	return propertyCase{tool: tool, property: property, scenario: scenario, kind: effectCase, run: run}
}

func rejectionCaseOf(tool, property, scenario string, run func(t *testing.T)) propertyCase {
	return propertyCase{tool: tool, property: property, scenario: scenario, kind: rejectionCase, run: run}
}

// structSchema derives the expected property -> description map and the
// required list from a struct type by reflection: property name is the json
// tag name; a field is required unless its json tag has omitempty or omitzero;
// the description is the jsonschema tag text. A field without a json or
// jsonschema tag, a json:"-" field and an unexported field are reported as
// errors (the alignment rule: the handler may only depend on inputs the schema
// shows).
func structSchema(t reflect.Type) (properties map[string]string, required []string, err error) {
	properties = map[string]string{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			return nil, nil, fmt.Errorf("field %s is unexported", f.Name)
		}
		jsonTag, ok := f.Tag.Lookup("json")
		if !ok {
			return nil, nil, fmt.Errorf("field %s has no json tag", f.Name)
		}
		name, opts, _ := strings.Cut(jsonTag, ",")
		if name == "-" {
			return nil, nil, fmt.Errorf("field %s is hidden with json:\"-\"", f.Name)
		}
		desc, ok := f.Tag.Lookup("jsonschema")
		if !ok {
			return nil, nil, fmt.Errorf("field %s has no jsonschema tag", f.Name)
		}
		properties[name] = desc
		optional := slices.Contains(strings.Split(opts, ","), "omitempty") || slices.Contains(strings.Split(opts, ","), "omitzero")
		if !optional {
			required = append(required, name)
		}
	}
	sort.Strings(required)
	return properties, required, nil
}

// enumDescription builds the expected text of an enum-like property from its
// source list: prefix, the values joined with ", " and the last separator "or".
func enumDescription(prefix string, values []string) string {
	if len(values) < 2 {
		return prefix + strings.Join(values, "")
	}
	return prefix + strings.Join(values[:len(values)-1], ", ") + " or " + values[len(values)-1]
}

// stringsOf converts a list of string-based values to plain strings.
func stringsOf[T ~string](values []T) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = string(v)
	}
	return out
}

// listedTool is a tool as a client sees it in tools/list.
type listedTool struct {
	description string
	properties  map[string]string
	required    []string
}

// listedTools returns the tools of a fresh server over a fake cluster, keyed by name.
func listedTools(t *testing.T) map[string]listedTool {
	t.Helper()
	srv, err := NewServerWithCluster(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)))
	if err != nil {
		t.Fatal(err)
	}
	return listTools(t, connectClient(t, srv))
}

// listTools returns the tools a session lists, keyed by name.
func listTools(t *testing.T, cs *mcp.ClientSession) map[string]listedTool {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]listedTool{}
	for _, tool := range res.Tools {
		schema, ok := tool.InputSchema.(map[string]any)
		if !ok {
			t.Fatalf("tool %s: input schema is %T", tool.Name, tool.InputSchema)
		}
		lt := listedTool{description: tool.Description, properties: map[string]string{}}
		for name, raw := range schema["properties"].(map[string]any) {
			lt.properties[name], _ = raw.(map[string]any)["description"].(string)
		}
		for _, r := range schema["required"].([]any) {
			lt.required = append(lt.required, r.(string))
		}
		sort.Strings(lt.required)
		out[tool.Name] = lt
	}
	return out
}

// missingPhrases returns the phrases of descriptionPhrases[tool] that the
// description lacks.
func missingPhrases(tool, description string) []string {
	var missing []string
	for _, p := range descriptionPhrases[tool] {
		if !strings.Contains(description, p) {
			missing = append(missing, p)
		}
	}
	return missing
}

func (s *serverSuite) TestSchemaRegression() {
	listed := listedTools(s.T())
	s.Equal(sortedToolNames(), sortedKeys(listed))
	s.Equal(sortedToolNames(), sortedKeys(expectedToolSchemas))
	for tool, input := range toolInputTypes {
		props, required, err := structSchema(reflect.TypeOf(input))
		s.Require().NoError(err, tool)
		got := listed[tool]
		s.Equal(props, got.properties, tool)
		s.Equal(required, got.required, tool)
		want := expectedToolSchemas[tool]
		s.Equal(want.Properties, sortedKeys(got.properties), tool)
		s.Equal(want.Required, got.required, tool)
		s.Contains(got.required, "verbosity", tool)
		s.NotEmpty(got.description, tool)
	}
	s.Contains(listed[ToolTop].properties, "sortBy")
	s.Contains(listed[ToolTop].properties, "limit")
}

func (s *serverSuite) TestLiteralPropertyTexts() {
	listed := listedTools(s.T())
	for tool, texts := range literalPropertyTexts {
		for property, want := range texts {
			s.Equal(want, listed[tool].properties[property], tool+"."+property)
		}
	}
}

func (s *serverSuite) TestStructSchemaRules() {
	type valid struct {
		A string `json:"a" jsonschema:"first"`
		B int    `json:"b,omitempty" jsonschema:"second"`
		C bool   `json:"c,omitzero" jsonschema:"third"`
	}
	props, required, err := structSchema(reflect.TypeOf(valid{}))
	s.Require().NoError(err)
	s.Equal(map[string]string{"a": "first", "b": "second", "c": "third"}, props)
	s.Equal([]string{"a"}, required)

	type hidden struct {
		Secret string `json:"-" jsonschema:"x"`
	}
	type unexported struct {
		secret string
	}
	type noJSON struct {
		Plain string `jsonschema:"x"`
	}
	type noSchema struct {
		Bare string `json:"bare"`
	}
	for want, typ := range map[string]reflect.Type{
		"field Secret is hidden with json:\"-\"": reflect.TypeOf(hidden{}),
		"field secret is unexported":             reflect.TypeOf(unexported{}),
		"field Plain has no json tag":            reflect.TypeOf(noJSON{}),
		"field Bare has no jsonschema tag":       reflect.TypeOf(noSchema{}),
	} {
		_, _, err := structSchema(typ)
		s.EqualError(err, want)
	}
}

func (s *serverSuite) TestVerbosityEnumAgreement() {
	listed := listedTools(s.T())
	want := enumDescription("Output detail: ", stringsOf(validVerbosities))
	s.Equal("Output detail: minimal, standard or full", want)
	for _, tool := range sortedToolNames() {
		s.Equal(want, listed[tool].properties["verbosity"], tool)
	}
	_, err := ParseVerbosity("loud")
	s.ErrorIs(err, ErrInvalidVerbosity)
	s.ErrorContains(err, "valid values: "+strings.Join(stringsOf(validVerbosities), ", "))
	for _, v := range validVerbosities {
		got, err := ParseVerbosity(string(v))
		s.Require().NoError(err)
		s.Equal(v, got)
	}
}

func (s *serverSuite) TestSortByEnumAgreement() {
	desc := listedTools(s.T())[ToolTop].properties["sortBy"]
	s.Contains(desc, "default")
	for _, v := range validSortBys {
		s.Contains(desc, string(v))
		got, err := ParseSortBy(string(v))
		s.Require().NoError(err)
		s.Equal(v, got)
	}
	_, err := ParseSortBy("usage")
	s.ErrorIs(err, ErrInvalidArgument)
	s.ErrorContains(err, "must be one of: "+strings.Join(stringsOf(validSortBys), ", "))
}

func (s *serverSuite) TestEnumDescriptionShapes() {
	s.Equal("pick a", enumDescription("pick ", []string{"a"}))
	s.Equal("pick a or b", enumDescription("pick ", []string{"a", "b"}))
	s.Equal("pick a, b or c", enumDescription("pick ", []string{"a", "b", "c"}))
}

func (s *serverSuite) TestCapTextsFollowConstants() {
	listed := listedTools(s.T())
	s.Contains(listed[ToolGet].description, fmt.Sprintf("at most %d rows", MaxListRows))
	s.Contains(listed[ToolGet].properties["limit"], fmt.Sprintf("at most %d;", MaxListRows))
	s.Contains(listed[ToolLogs].description, fmt.Sprintf("at most %d MiB", MaxLogBytes>>20))
	s.Zero(MaxLogBytes % (1 << 20))
	s.Contains(listed[ToolTop].description, fmt.Sprintf("at most %d pods and node lists at most %d", MaxTopPods, MaxListRows))
	s.Contains(listed[ToolTop].properties["limit"], fmt.Sprintf("pods at most %d, nodes at most %d", MaxTopPods, MaxListRows))
}

func (s *serverSuite) TestDescriptionPhrases() {
	listed := listedTools(s.T())
	s.Equal(sortedToolNames(), sortedKeys(descriptionPhrases))
	for tool := range descriptionPhrases {
		s.Empty(missingPhrases(tool, listed[tool].description), tool)
	}
	prev := -1
	for _, p := range descriptionPhrases[ToolAPIResource] {
		i := strings.Index(listed[ToolAPIResource].description, p)
		s.Greater(i, prev, "api_resources phrase out of order: %q", p)
		prev = i
	}
	s.Equal([]string{"TSV"}, missingPhrases(ToolAPIVersions, "no format"), "a missing phrase is reported")
}

func (s *serverSuite) TestEveryPropertyHasBehaviorCase() {
	listed := listedTools(s.T())
	kinds := map[string]map[string]map[caseKind]bool{}
	for _, c := range allPropertyCases() {
		s.NotEmpty(c.scenario, c.tool+"."+c.property)
		s.NotNil(c.run, c.scenario)
		if kinds[c.tool] == nil {
			kinds[c.tool] = map[string]map[caseKind]bool{}
		}
		if kinds[c.tool][c.property] == nil {
			kinds[c.tool][c.property] = map[caseKind]bool{}
		}
		kinds[c.tool][c.property][c.kind] = true
	}
	s.Equal(sortedToolNames(), sortedKeys(kinds))
	for tool, lt := range listed {
		s.Equal(sortedKeys(lt.properties), sortedKeys(kinds[tool]), tool)
		for property := range lt.properties {
			s.True(kinds[tool][property][effectCase], "%s.%s has no effect case", tool, property)
		}
	}
	for _, r := range restrictedProperties {
		for _, tool := range r.tools {
			for _, property := range r.properties {
				s.True(kinds[tool][property][rejectionCase], "%s.%s has no rejection case", tool, property)
			}
		}
	}
}

func (s *serverSuite) TestInitializeReportsVersionAndListChanged() {
	srv, err := NewServerWithCluster(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)))
	s.Require().NoError(err)
	init := connectClient(s.T(), srv).InitializeResult()
	s.Equal("mcp-k8s", init.ServerInfo.Name)
	s.Equal(serverVersion, init.ServerInfo.Version)
	s.Equal("1.1.0", init.ServerInfo.Version)
	s.Require().NotNil(init.Capabilities.Tools)
	s.True(init.Capabilities.Tools.ListChanged)
}

func (s *serverSuite) TestSessionsListIdenticalSchemas() {
	first := listedTools(s.T())
	second := listedTools(s.T())
	s.Equal(first, second)
}

// suiteFor binds a suite value to t so property cases can reuse the suite's
// fixtures and helpers outside suite.Run.
func suiteFor[S interface{ SetT(*testing.T) }](t *testing.T, s S) S {
	s.SetT(t)
	return s
}
