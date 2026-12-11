package everything

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type WiringTestSuite struct {
	suite.Suite
	ctx     context.Context
	cancel  context.CancelFunc
	session *mcp.ClientSession
	logs    chan *mcp.LoggingMessageParams
}

func TestWiringSuite(t *testing.T) {
	suite.Run(t, new(WiringTestSuite))
}

func (s *WiringTestSuite) SetupTest() {
	s.ctx, s.cancel = context.WithTimeout(context.Background(), 30*time.Second)
	server, err := NewServer(s.ctx, Options{})
	s.Require().NoError(err)

	serverT, clientT := mcp.NewInMemoryTransports()
	_, err = server.Connect(s.ctx, serverT, nil)
	s.Require().NoError(err)

	s.logs = make(chan *mcp.LoggingMessageParams, 16)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, &mcp.ClientOptions{
		LoggingMessageHandler: func(_ context.Context, r *mcp.LoggingMessageRequest) {
			select {
			case s.logs <- r.Params:
			default:
			}
		},
	})
	s.session, err = client.Connect(s.ctx, clientT, nil)
	s.Require().NoError(err)
}

func (s *WiringTestSuite) TearDownTest() {
	_ = s.session.Close()
	s.cancel()
}

func (s *WiringTestSuite) TestToolsRegistered() {
	res, err := s.session.ListTools(s.ctx, nil)
	s.Require().NoError(err)
	names := map[string]bool{}
	for _, t := range res.Tools {
		names[t.Name] = true
	}
	for _, want := range []string{"echo", "get-sum", "get-env", "get-tiny-image", "get-annotated-message",
		"get-structured-content", "gzip-file-as-resource", "get-roots-list",
		"trigger-elicitation-request", "trigger-sampling-request"} {
		s.True(names[want], "missing tool %s", want)
	}
}

func (s *WiringTestSuite) TestCallRegisteredTools() {
	res, err := s.session.CallTool(s.ctx, &mcp.CallToolParams{Name: "get-tiny-image"})
	s.Require().NoError(err)
	s.Len(res.Content, 3)

	res, err = s.session.CallTool(s.ctx, &mcp.CallToolParams{
		Name: "get-annotated-message", Arguments: map[string]any{"messageType": "success", "includeImage": true}})
	s.Require().NoError(err)
	s.Len(res.Content, 2)

	res, err = s.session.CallTool(s.ctx, &mcp.CallToolParams{
		Name: "get-structured-content", Arguments: map[string]any{"location": "Chicago"}})
	s.Require().NoError(err)
	s.False(res.IsError)
}

func (s *WiringTestSuite) TestPromptsRegistered() {
	res, err := s.session.ListPrompts(s.ctx, nil)
	s.Require().NoError(err)
	s.Len(res.Prompts, 2)
}

func (s *WiringTestSuite) TestResourceTemplates() {
	tpls, err := s.session.ListResourceTemplates(s.ctx, nil)
	s.Require().NoError(err)
	s.Len(tpls.ResourceTemplates, 2)

	txt, err := s.session.ReadResource(s.ctx, &mcp.ReadResourceParams{URI: "demo://resource/dynamic/text/7"})
	s.Require().NoError(err)
	s.Contains(txt.Contents[0].Text, "text resource 7")

	blob, err := s.session.ReadResource(s.ctx, &mcp.ReadResourceParams{URI: "demo://resource/dynamic/blob/3"})
	s.Require().NoError(err)
	s.Contains(string(blob.Contents[0].Blob), "blob resource 3")

	for _, bad := range []string{"demo://resource/dynamic/text/0", "demo://resource/dynamic/text/abc", "demo://resource/dynamic/blob/-1"} {
		_, err = s.session.ReadResource(s.ctx, &mcp.ReadResourceParams{URI: bad})
		s.Error(err, bad)
	}
}

func (s *WiringTestSuite) TestSimulatedLoggingStartsPerSession() {
	s.Require().NoError(s.session.SetLoggingLevel(s.ctx, &mcp.SetLoggingLevelParams{Level: "debug"}))
	select {
	case msg := <-s.logs:
		s.Contains(msg.Data, "message")
	case <-time.After(10 * time.Second):
		s.Fail("no simulated log message received")
	}
}

func (s *WiringTestSuite) TestSessionEndStopsSimulations() {
	s.Require().NoError(s.session.Close())
	s.Eventually(func() bool {
		loggingMu.RLock()
		defer loggingMu.RUnlock()
		intervalsMu.RLock()
		defer intervalsMu.RUnlock()
		return len(loggingIntervals) == 0 && len(updateIntervals) == 0
	}, 5*time.Second, 50*time.Millisecond)
}

func (s *WiringTestSuite) TestApplyGzipOptions() {
	oldSize, oldTime, oldDomains := gzipMaxFetchSize, gzipMaxFetchTimeMillis, gzipAllowedDomains
	defer func() { gzipMaxFetchSize, gzipMaxFetchTimeMillis, gzipAllowedDomains = oldSize, oldTime, oldDomains }()

	applyGzipOptions(Options{GzipMaxFetchSize: 123, GzipMaxFetchTimeMillis: 456, GzipAllowedDomains: " Example.com, ,b.org"})
	s.Equal(123, gzipMaxFetchSize)
	s.Equal(456, gzipMaxFetchTimeMillis)
	s.Equal([]string{"example.com", "b.org"}, gzipAllowedDomains)

	applyGzipOptions(Options{}) // zero values leave settings untouched
	s.Equal(123, gzipMaxFetchSize)
}
