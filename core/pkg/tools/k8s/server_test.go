package k8s

import (
	"context"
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

func (s *serverSuite) TestDescribeDescriptionExplainsVerbosity() {
	srv, err := NewServerWithCluster(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)))
	s.Require().NoError(err)
	res, err := connectClient(s.T(), srv).ListTools(context.Background(), nil)
	s.Require().NoError(err)
	for _, tool := range res.Tools {
		if tool.Name == ToolDescribe {
			s.Contains(tool.Description, "summary")
			s.Contains(tool.Description, "complete object")
			return
		}
	}
	s.Fail("describe tool not listed")
}

func (s *serverSuite) TestTextResultAppendsWarnings() {
	res := textResult("payload", "  first ", "second")
	s.Require().Len(res.Content, 3)
	s.Equal("payload", resultText(s.T(), res, 0))
	s.Equal("# warning: first", resultText(s.T(), res, 1))
	s.Equal("# warning: second", resultText(s.T(), res, 2))
}
