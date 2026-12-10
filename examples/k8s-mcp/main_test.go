package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

// Coverage exception (documented per CLAUDE.md): runK8sMCPExample and main are
// not unit-tested. runK8sMCPExample spawns `go run ../../cmd/k8s-mcp` as a
// subprocess and talks stdio to it against a live kubeconfig/cluster, and main
// calls krait's Execute and log.Fatal, which parse os.Args and exit the
// process. resolveKubeconfig and printTool are tested directly.

type ExampleTestSuite struct {
	suite.Suite
}

func TestExampleTestSuite(t *testing.T) {
	suite.Run(t, new(ExampleTestSuite))
}

func (s *ExampleTestSuite) TestMissingKubeconfigGivesClearError() {
	_, err := resolveKubeconfig(filepath.Join(s.T().TempDir(), "absent"))
	s.Require().Error(err)
	s.Contains(err.Error(), "kubeconfig not found")
	s.Contains(err.Error(), "--kubeconfig")
}

func (s *ExampleTestSuite) TestExistingKubeconfigIsReturned() {
	path := filepath.Join(s.T().TempDir(), "config")
	s.Require().NoError(os.WriteFile(path, []byte("x"), 0o600))
	got, err := resolveKubeconfig(path)
	s.Require().NoError(err)
	s.Equal(path, got)
}

func (s *ExampleTestSuite) TestEnvFallback() {
	path := filepath.Join(s.T().TempDir(), "config")
	s.Require().NoError(os.WriteFile(path, []byte("x"), 0o600))
	s.T().Setenv("KUBECONFIG", path+string(os.PathListSeparator)+"/other")
	got, err := resolveKubeconfig("")
	s.Require().NoError(err)
	s.Equal(path, got)
}

func (s *ExampleTestSuite) TestHomeFallback() {
	home := s.T().TempDir()
	s.T().Setenv("HOME", home)
	s.T().Setenv("KUBECONFIG", "")
	_, err := resolveKubeconfig("")
	s.Require().Error(err)
	s.Contains(err.Error(), filepath.Join(home, ".kube", "config"))

	s.Require().NoError(os.MkdirAll(filepath.Join(home, ".kube"), 0o700))
	s.Require().NoError(os.WriteFile(filepath.Join(home, ".kube", "config"), []byte("x"), 0o600))
	got, err := resolveKubeconfig("")
	s.Require().NoError(err)
	s.Equal(filepath.Join(home, ".kube", "config"), got)
}

func (s *ExampleTestSuite) session() *mcp.ClientSession {
	ctx := context.Background()
	server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "ok", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hello"}}}, nil
		})
	server.AddTool(&mcp.Tool{Name: "bad", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "boom"}}}, nil
		})
	ct, st := mcp.NewInMemoryTransports()
	_, err := server.Connect(ctx, st, nil)
	s.Require().NoError(err)
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, ct, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = sess.Close() })
	return sess
}

func (s *ExampleTestSuite) TestPrintTool() {
	sess := s.session()
	s.NoError(printTool(context.Background(), sess, "ok", map[string]any{}))
	err := printTool(context.Background(), sess, "bad", map[string]any{})
	s.Require().Error(err)
	s.Contains(err.Error(), "tool error")
	s.Error(printTool(context.Background(), sess, "missing", map[string]any{}))
}
