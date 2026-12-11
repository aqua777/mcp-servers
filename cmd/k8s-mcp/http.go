package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/aqua777/mcp-servers/core/pkg/tools/k8s"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// mcpPath is the fixed Streamable HTTP endpoint path.
	mcpPath = "/mcp"
	// readHeaderTimeout is a hard limit on reading request headers.
	readHeaderTimeout = 10 * time.Second
	// shutdownTimeout is how long a shutdown waits for connections to close
	// before the remaining ones are closed forcibly.
	shutdownTimeout = 5 * time.Second
)

// serveHTTP serves MCP over Streamable HTTP on the given listener at /mcp
// until ctx is cancelled, then shuts the http.Server down.
//
// A new *mcp.Server is built for every MCP session by calling newServer from
// the StreamableHTTPHandler getServer callback. If newServer returns an error
// the error is logged and the callback returns nil (the SDK answers the
// request with an HTTP error). The handler uses an in-memory event store.
// No CORS, no auth.
//
// Shutdown: when ctx is cancelled every open request context is cancelled
// first, which ends long-lived MCP streams and interrupts tool calls that are
// still running (their clients see an error). The server then waits up to
// shutdownTimeout for the connections to close, and closes any that remain,
// logging that fact. A stop requested through ctx is a normal exit and returns
// nil, also when connections had to be closed.
//
// The listener is closed by serveHTTP.
//
// Raises:
//
//	error: newServer is nil
//	error: http.Server.Serve failed with an error other than http.ErrServerClosed
func serveHTTP(ctx context.Context, listener net.Listener, newServer func() (*mcp.Server, error)) error {
	return serveHTTPWithTimeout(ctx, listener, newServer, shutdownTimeout)
}

// serveHTTPWithTimeout is serveHTTP with an explicit limit for waiting on
// connections during shutdown.
func serveHTTPWithTimeout(ctx context.Context, listener net.Listener, newServer func() (*mcp.Server, error), timeout time.Duration) error {
	if newServer == nil {
		_ = listener.Close()
		return errors.New("newServer must not be nil")
	}
	// connCtx is the base context of every request; cancelling it ends
	// long-lived streams so that Shutdown does not wait for them.
	connCtx, cancelConns := context.WithCancel(context.Background())
	defer cancelConns()
	srv := &http.Server{
		Handler:           newMux(newServer),
		ReadHeaderTimeout: readHeaderTimeout,
		BaseContext:       func(net.Listener) context.Context { return connCtx },
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(listener) }()

	select {
	case err := <-serveErr:
		return serveResult(err)
	case <-ctx.Done():
	}
	logger.Event(k8s.LevelInfo, "shutting down: stopping the MCP server")
	cancelConns()
	err := shutdown(srv, serveErr, timeout)
	if err == nil {
		logger.Event(k8s.LevelInfo, "server stopped")
	}
	return err
}

// newMux routes /mcp to a Streamable HTTP handler; every other path is 404.
func newMux(newServer func() (*mcp.Server, error)) *http.ServeMux {
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return sessionServer(newServer)
	}, &mcp.StreamableHTTPOptions{
		EventStore: mcp.NewMemoryEventStore(&mcp.MemoryEventStoreOptions{}),
	})
	mux := http.NewServeMux()
	mux.Handle(mcpPath, handler)
	return mux
}

// sessionServer builds the server for one MCP session, logging and returning
// nil on failure so the SDK answers with an HTTP error.
func sessionServer(newServer func() (*mcp.Server, error)) *mcp.Server {
	srv, err := newServer()
	if err != nil {
		logger.Eventf(k8s.LevelError, "failed to build MCP server for session: %v", err)
		return nil
	}
	return srv
}

// shutdown stops srv, waiting up to timeout for connections to close, and
// waits for Serve to return. Connections still open when the timeout expires
// are closed and reported with a log line; that is not an error, because the
// stop itself was requested.
func shutdown(srv *http.Server, serveErr <-chan error, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		logger.Eventf(k8s.LevelWarn, "shutdown did not finish within %s (%v); closing remaining connections", timeout, err)
		_ = srv.Close()
	}
	return serveResult(<-serveErr)
}

// serveResult maps the result of http.Server.Serve to serveHTTP's result.
func serveResult(err error) error {
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return fmt.Errorf("http server failed: %w", err)
}

// bindListener validates and binds the --listen value.
//
// Raises:
//
//	error: listen is empty or not parseable by net.SplitHostPort
//	error: port is not numeric or outside 0..65535
//	error: bind failed (address in use, permission denied)
func bindListener(listen string) (net.Listener, error) {
	if listen == "" {
		return nil, errors.New("listen address must not be empty; expected host:port")
	}
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, fmt.Errorf("invalid listen address %q: %w", listen, err)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return nil, fmt.Errorf("invalid port %q in listen address %q: must be a number in 0..65535", port, listen)
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, fmt.Errorf("binding %q: %w", listen, err)
	}
	return listener, nil
}
