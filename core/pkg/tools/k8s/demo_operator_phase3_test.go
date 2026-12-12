package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type demoOperatorPhase3Suite struct{ suite.Suite }

func TestDemoOperatorPhase3(t *testing.T) { suite.Run(t, new(demoOperatorPhase3Suite)) }

// call runs a tool through an MCP client and returns the primary text block.
func (s *demoOperatorPhase3Suite) call(cs *mcp.ClientSession, name string, args map[string]any) string {
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%v", res.Content)
	return resultText(s.T(), res, 0)
}

// TestEventsCollapseInGetAndDescribe prints 12 server event rows collapsed to
// 3 by get at standard, unchanged at full, and the collapsed events block of
// describe pod web-1.
func (s *demoOperatorPhase3Suite) TestEventsCollapseInGetAndDescribe() {
	cluster := newGetCluster(tableClient("prod", eventTable()), podFixture())
	cluster.core = eventsClient(typedEvents(), nil)
	srv, err := NewServerWithCluster(cluster)
	s.Require().NoError(err)
	cs := connectClient(s.T(), srv)

	out := s.call(cs, ToolGet, map[string]any{"verbosity": "standard", "resource": "events", "namespace": "prod"})
	fmt.Printf("--- get events standard (12 server rows) ---\n%s", out)
	rows := strings.Count(out, "\n") - 1
	fmt.Printf("rows: %d (server: %d)\n", rows, len(eventTable().Rows))
	s.Equal(3, rows)
	s.Contains(out, "2m\tWarning\tBackOff\tpod/web-1\t3h\t10\tBack-off restarting failed container\n")

	out = s.call(cs, ToolGet, map[string]any{"verbosity": "full", "resource": "events", "namespace": "prod"})
	fmt.Printf("--- get events full ---\nrows: %d\n", strings.Count(out, "\n")-1)
	s.Equal(12, strings.Count(out, "\n")-1)

	out = s.call(cs, ToolDescribe, map[string]any{"verbosity": "standard", "resource": "pods", "name": "web-1", "namespace": "prod"})
	events := out[strings.Index(out, "events:"):]
	fmt.Printf("--- describe pod web-1 events (standard) ---\n%s", events)
	s.Contains(events, "- count: 10\n  firstTimestamp: \"2026-12-10T09:00:00Z\"\n  lastTimestamp: \"2026-12-10T11:58:00Z\"\n  message: Back-off restarting failed container\n  reason: BackOff\n  type: Warning\n")
	s.Equal(3, strings.Count(events, "- count:"))
}
