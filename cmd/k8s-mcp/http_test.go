package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type httpSuite struct{ suite.Suite }

func TestHTTPSuite(t *testing.T) { suite.Run(t, new(httpSuite)) }

// pingInput is the input of the test tool.
type pingInput struct {
	Message string `json:"message"`
}

// pingServer builds a server exposing a single "ping" tool.
func pingServer() (*mcp.Server, error) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "ping", Description: "echo"},
		func(_ context.Context, _ *mcp.CallToolRequest, in pingInput) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong " + in.Message}}}, nil, nil
		})
	return srv, nil
}

// startServe runs serveHTTP on a loopback listener and returns its address,
// a cancel function and the channel carrying serveHTTP's result.
func (s *httpSuite) startServe(newServer func() (*mcp.Server, error)) (string, context.CancelFunc, <-chan error) {
	listener, err := bindListener("127.0.0.1:0")
	s.Require().NoError(err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveHTTP(ctx, listener, newServer) }()
	s.T().Cleanup(cancel)
	return listener.Addr().String(), cancel, done
}

func (s *httpSuite) TestClientCanCallTool() {
	addr, cancel, done := s.startServe(pingServer)

	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: "http://" + addr + "/mcp"}, nil)
	s.Require().NoError(err)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: map[string]any{"message": "hi"}})
	s.Require().NoError(err)
	s.Equal("pong hi", res.Content[0].(*mcp.TextContent).Text)
	s.Require().NoError(cs.Close())

	cancel()
	s.NoError(<-done)
}

func (s *httpSuite) TestOtherPathIs404() {
	addr, _, _ := s.startServe(pingServer)
	resp, err := http.Get("http://" + addr + "/other")
	s.Require().NoError(err)
	defer resp.Body.Close()
	s.Equal(http.StatusNotFound, resp.StatusCode)
}

func (s *httpSuite) TestNewServerErrorFailsRequestButKeepsServing() {
	var calls atomic.Int32
	addr, _, done := s.startServe(func() (*mcp.Server, error) {
		calls.Add(1)
		return nil, errors.New("boom")
	})
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()

	_, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: "http://" + addr + "/mcp", MaxRetries: -1}, nil)
	s.Error(err)
	s.Positive(calls.Load())

	resp, err := http.Get("http://" + addr + "/other")
	s.Require().NoError(err)
	resp.Body.Close()
	s.Equal(http.StatusNotFound, resp.StatusCode)
	select {
	case err := <-done:
		s.Failf("serveHTTP returned", "%v", err)
	default:
	}
}

func (s *httpSuite) TestContextCancelReturnsNil() {
	_, cancel, done := s.startServe(pingServer)
	cancel()
	select {
	case err := <-done:
		s.NoError(err)
	case <-time.After(10 * time.Second):
		s.Fail("serveHTTP did not return after cancel")
	}
}

func (s *httpSuite) TestNilNewServer() {
	listener, err := bindListener("127.0.0.1:0")
	s.Require().NoError(err)
	err = serveHTTP(context.Background(), listener, nil)
	s.Error(err)
	_, dialErr := net.Dial("tcp", listener.Addr().String())
	s.Error(dialErr, "listener must be closed")
}

func (s *httpSuite) TestServeFailureIsReported() {
	listener, err := bindListener("127.0.0.1:0")
	s.Require().NoError(err)
	s.Require().NoError(listener.Close())
	err = serveHTTP(context.Background(), listener, pingServer)
	s.Error(err)
	s.Contains(err.Error(), "http server failed")
}

func (s *httpSuite) TestServeResult() {
	s.NoError(serveResult(nil))
	s.NoError(serveResult(http.ErrServerClosed))
	s.Error(serveResult(errors.New("x")))
}

// TestShutdownWaitsForServe checks that shutdown blocks until Serve reports.
func (s *httpSuite) TestShutdownWaitsForServe() {
	const delay = 100 * time.Millisecond
	serveErr := make(chan error)
	go func() {
		time.Sleep(delay)
		serveErr <- http.ErrServerClosed
	}()
	start := time.Now()
	s.NoError(shutdown(&http.Server{}, serveErr, time.Second))
	s.GreaterOrEqual(time.Since(start), delay)
}

// TestServeHTTPClosesStuckConnectionsWithoutError holds a connection with an
// unfinished request open, so the connections cannot drain. After the
// (shortened) timeout serveHTTPWithTimeout must close it, log that fact, and
// still report a normal stop rather than an error.
func (s *httpSuite) TestServeHTTPClosesStuckConnectionsWithoutError() {
	logs := captureLog(s.T())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serveHTTPWithTimeout(ctx, listener, pingServer, 100*time.Millisecond) }()

	conn, err := net.Dial("tcp", listener.Addr().String())
	s.Require().NoError(err)
	defer conn.Close()
	_, err = conn.Write([]byte("GET /mcp HTTP/1.1\r\nHost: x\r\n"))
	s.Require().NoError(err)

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		s.NoError(err)
	case <-time.After(5 * time.Second):
		s.Fail("serveHTTPWithTimeout did not return")
	}
	s.GreaterOrEqual(time.Since(start), 100*time.Millisecond, "must have waited for the timeout")
	s.Less(time.Since(start), 3*time.Second)
	s.Contains(logs.String(), "closing remaining connections")
	s.Contains(logs.String(), "server stopped")
}

func (s *httpSuite) TestBindListener() {
	for _, bad := range []string{"", "8080", "host:abc", "127.0.0.1:70000", "127.0.0.1:"} {
		l, err := bindListener(bad)
		s.Error(err, bad)
		s.Nil(l)
	}

	l, err := bindListener("127.0.0.1:0")
	s.Require().NoError(err)
	defer l.Close()
	s.True(strings.HasPrefix(l.Addr().String(), "127.0.0.1:"))

	_, err = bindListener(l.Addr().String())
	s.Require().Error(err)
	s.Contains(err.Error(), "in use")
}
