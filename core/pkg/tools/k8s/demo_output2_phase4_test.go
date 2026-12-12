package k8s

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type demoOutput2Phase4Suite struct{ suite.Suite }

func TestDemoOutput2Phase4(t *testing.T) { suite.Run(t, new(demoOutput2Phase4Suite)) }

// TestSchemaAlignment prints the tool listing against the pinned schemas, the
// property behavior coverage, the enum agreement, the description phrases and
// the initialize result.
func (s *demoOutput2Phase4Suite) TestSchemaAlignment() {
	listed := listedTools(s.T())

	fmt.Println("--- tools/list ---")
	for _, tool := range sortedToolNames() {
		props, required, err := structSchema(reflect.TypeOf(toolInputTypes[tool]))
		s.Require().NoError(err)
		got, want := listed[tool], expectedToolSchemas[tool]
		s.Equal(props, got.properties, tool)
		s.Equal(want.Properties, sortedKeys(got.properties), tool)
		s.Equal(want.Required, got.required, tool)
		s.Equal(required, got.required, tool)
		unit := "properties"
		if len(got.properties) == 1 {
			unit = "property"
		}
		fmt.Printf("%-14s %d %s  required: %s  schema=struct=pinned  OK\n", tool, len(got.properties), unit, strings.Join(got.required, ","))
	}
	fmt.Printf("top sortBy: %q\n", listed[ToolTop].properties["sortBy"])

	fmt.Println("--- property behavior coverage ---")
	effects, properties := map[string]bool{}, 0
	for _, c := range allPropertyCases() {
		if c.kind == effectCase {
			effects[c.tool+"."+c.property] = true
		}
	}
	for tool, lt := range listed {
		for property := range lt.properties {
			properties++
			s.True(effects[tool+"."+property], "%s.%s has no effect case", tool, property)
		}
	}
	s.Equal(36, properties)
	fmt.Printf("%d of %d properties have an effect case; %d restrictions have a rejection case\n", len(effects), properties, len(restrictedProperties))
	s.Equal(properties, len(effects))
	s.Len(restrictedProperties, 18)

	fmt.Println("--- enum agreement ---")
	verbosity := enumDescription("Output detail: ", stringsOf(validVerbosities))
	for tool, lt := range listed {
		s.Equal(verbosity, lt.properties["verbosity"], tool)
	}
	for _, v := range validSortBys {
		s.Contains(listed[ToolTop].properties["sortBy"], string(v))
	}
	fmt.Printf("verbosity text == validVerbosities (%d tools)   sortBy names == validSortBys\n", len(listed))

	fmt.Println("--- description phrases ---")
	var summary []string
	for _, tool := range []string{ToolGet, ToolDescribe, ToolLogs, ToolTop, ToolExplain, ToolAPIResource, ToolAPIVersions} {
		total := len(descriptionPhrases[tool])
		missing := missingPhrases(tool, listed[tool].description)
		s.Empty(missing, tool)
		summary = append(summary, fmt.Sprintf("%s: %d/%d", tool, total-len(missing), total))
	}
	fmt.Println(strings.Join(summary, "  "))

	fmt.Println("--- initialize ---")
	srv, err := NewServerWithCluster(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)))
	s.Require().NoError(err)
	init := connectClient(s.T(), srv).InitializeResult()
	s.Equal("mcp-k8s", init.ServerInfo.Name)
	s.Equal("1.1.0", init.ServerInfo.Version)
	s.Require().NotNil(init.Capabilities.Tools)
	s.True(init.Capabilities.Tools.ListChanged)
	fmt.Printf("server %s %s, tools.listChanged=%t\n", init.ServerInfo.Name, init.ServerInfo.Version, init.Capabilities.Tools.ListChanged)
}
