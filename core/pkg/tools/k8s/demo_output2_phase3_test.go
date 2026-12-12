package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type demoOutput2Phase3Suite struct{ suite.Suite }

func TestDemoOutput2Phase3(t *testing.T) { suite.Run(t, new(demoOutput2Phase3Suite)) }

// callAll runs a tool and returns the text of every content block.
func (s *demoOutput2Phase3Suite) callAll(cs *mcp.ClientSession, name string, args map[string]any) []string {
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%v", res.Content)
	var out []string
	for i := range res.Content {
		out = append(out, resultText(s.T(), res, i))
	}
	return out
}

// TestEventColumnOrder prints get events at standard (message last) and full
// (server order).
func (s *demoOutput2Phase3Suite) TestEventColumnOrder() {
	srv, err := NewServerWithCluster(newGetCluster(tableClient("prod", eventTable())))
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)

	out := s.callAll(cs, ToolGet, map[string]any{"verbosity": "standard", "resource": "events", "namespace": "prod"})[0]
	fmt.Printf("--- get events standard (12 server rows) ---\n%s", out)
	rows := strings.Count(out, "\n") - 1
	fmt.Printf("rows: %d (server: %d)\n", rows, len(eventTable().Rows))
	s.Equal(3, rows)
	s.True(strings.HasPrefix(out, "LAST SEEN\tTYPE\tREASON\tOBJECT\tFIRST SEEN\tCOUNT\tMESSAGE\n"), out)
	s.Contains(out, "2m\tWarning\tBackOff\tpod/web-1\t3h\t10\tBack-off restarting failed container\n")

	out = s.callAll(cs, ToolGet, map[string]any{"verbosity": "full", "resource": "events", "namespace": "prod"})[0]
	fmt.Printf("--- get events full ---\ncolumns: server order, rows: %d\n", strings.Count(out, "\n")-1)
	s.True(strings.HasPrefix(out, "LAST SEEN\tTYPE\tREASON\tOBJECT\tMESSAGE\tFIRST SEEN\tCOUNT\tNAME\n"), out)
	s.Equal(12, strings.Count(out, "\n")-1)
}

// TestEmptyLogs prints the empty-log warning at minimal and, with
// sinceSeconds, at full.
func (s *demoOutput2Phase3Suite) TestEmptyLogs() {
	cluster := newFakeCluster(newFakeDiscovery(nil))
	cluster.core = newLogsCore(textSource(""), newPod("prod", "web-1", []string{"app"}))
	srv, err := NewServerWithCluster(cluster)
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)

	blocks := s.callAll(cs, ToolLogs, map[string]any{"verbosity": "minimal", "namespace": "prod", "pod": "web-1"})
	fmt.Printf("--- logs empty, minimal ---\n<empty text>\n%s\n", blocks[1])
	s.Require().Len(blocks, 2)
	s.Equal("", blocks[0])
	s.Equal("# warning: "+emptyBase+emptyTail+emptyRestart, blocks[1])

	blocks = s.callAll(cs, ToolLogs, map[string]any{"verbosity": "full", "namespace": "prod", "pod": "web-1", "sinceSeconds": 60})
	fmt.Printf("--- logs empty, sinceSeconds=60, full ---\n<empty text>\n%s%s\n", blocks[1], blocks[2])
	s.Require().Len(blocks, 3)
	s.Contains(blocks[1], "bytes: 0\n")
	s.Contains(blocks[2], " in the last 60 seconds")
	s.Contains(blocks[2], "; try a larger sinceSeconds or omit it"+emptyRestart)
}
