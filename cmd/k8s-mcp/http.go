package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aqua777/krait"
	k8stools "github.com/aqua777/mcp-servers/core/pkg/tools/k8s"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Transport names accepted by --transport.
const (
	transportStdio = "stdio"
	transportHTTP  = "http"
)

// Defaults applied when the corresponding HTTP flag is unset.
const (
	defaultListen         = "127.0.0.1:8080"
	defaultSessionTimeout = 30 * time.Minute
)

// shutdownGrace is the time serveHTTP waits for in-flight requests.
const shutdownGrace = 5 * time.Second

// readHeaderTimeout bounds how long a client may take to send request headers.
const readHeaderTimeout = 10 * time.Second

// httpConfig is the validated HTTP-mode configuration.
type httpConfig struct {
	// Listen is the host:port to bind. Never empty.
	Listen string
	// Token is the required bearer token. Empty only when Listen is loopback.
	Token string
	// SessionTimeout closes sessions with no requests for this long. Always > 0.
	SessionTimeout time.Duration
}

// parseTransport validates the --transport value. An empty raw value means
// stdio; the result is transportStdio or transportHTTP. Any other value,
// including "sse", is an error whose message lists the valid transports
// ("stdio, http").
func parseTransport(raw string) (string, error) {
	switch raw {
	case "", transportStdio:
		return transportStdio, nil
	case transportHTTP:
		return transportHTTP, nil
	}
	return "", fmt.Errorf("--transport must be one of: %s, %s; got %q", transportStdio, transportHTTP, raw)
}

// isLoopbackListen reports whether binding to listen exposes the server only to
// the local machine.
//
// The listen argument is a host:port string. The result is true for
// "localhost", 127.0.0.0/8 and ::1 hosts, and false for every other host,
// including the unspecified addresses ("0.0.0.0", "::") and an empty host
// (":8080"), which bind all interfaces. It is an error when listen is not a
// valid host:port (missing or non-numeric port).
func isLoopbackListen(listen string) (bool, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return false, fmt.Errorf("invalid listen address %q: %w", listen, err)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return false, fmt.Errorf("invalid listen address %q: port must be a number", listen)
	}
	if strings.EqualFold(host, "localhost") {
		return true, nil
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback(), nil
}

// httpConfigFromFlags builds the HTTP configuration from the --listen,
// --auth-token and --session-timeout flag values, resolving unset values to
// 127.0.0.1:8080, no token and 30m respectively, and applies validateHTTPConfig.
//
// It fails when --listen is unparsable, when --session-timeout is not a
// positive Go duration, or when validateHTTPConfig rejects the result.
func httpConfigFromFlags() (httpConfig, error) {
	timeout, err := parsePositiveDuration("session-timeout", krait.GetString(keySessionTimeout))
	if err != nil {
		return httpConfig{}, err
	}
	if timeout == 0 {
		timeout = defaultSessionTimeout
	}
	cfg := httpConfig{
		Listen:         krait.GetString(keyListen),
		Token:          krait.GetString(keyAuthToken),
		SessionTimeout: timeout,
	}
	if cfg.Listen == "" {
		cfg.Listen = defaultListen
	}
	if err := validateHTTPConfig(cfg); err != nil {
		return httpConfig{}, err
	}
	return cfg, nil
}

// httpOnlyFlags lists the flags that only apply to HTTP mode, in warning order.
var httpOnlyFlags = []struct{ name, key string }{
	{"listen", keyListen},
	{"auth-token", keyAuthToken},
	{"session-timeout", keySessionTimeout},
}

// warnIgnoredHTTPFlags writes one warning line per HTTP-only flag that was
// supplied (non-empty value) while the transport is stdio.
//
// The w argument is the destination (os.Stderr in production). It returns the
// number of warnings written and never fails.
func warnIgnoredHTTPFlags(w io.Writer) int {
	warnings := 0
	for _, f := range httpOnlyFlags {
		if krait.GetString(f.key) != "" {
			fmt.Fprintf(w, "warning: --%s is ignored in stdio mode (it only applies with --transport http)\n", f.name)
			warnings++
		}
	}
	return warnings
}

// validateHTTPConfig enforces the exposure rule.
//
// It fails when Listen is not valid, or is not loopback and Token is empty (the
// message names --auth-token and says the bind address is reachable from other
// hosts).
func validateHTTPConfig(cfg httpConfig) error {
	loopback, err := isLoopbackListen(cfg.Listen)
	if err != nil {
		return fmt.Errorf("--listen: %w", err)
	}
	if !loopback && cfg.Token == "" {
		return fmt.Errorf("--auth-token (or K8S_MCP_AUTH_TOKEN) is required: bind address %q is reachable from other hosts", cfg.Listen)
	}
	return nil
}

// tokenDigest hashes s so that comparisons run over fixed-length values.
func tokenDigest(s string) [sha256.Size]byte {
	return sha256.Sum256([]byte(s))
}

// bearerTokenOf extracts the token from an "Authorization: Bearer <token>"
// header value; the scheme match is case-insensitive.
func bearerTokenOf(header string) (string, bool) {
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return token, true
}

// bearerAuth wraps next so that only requests carrying the configured token are
// served.
//
// The token argument is the expected bearer token; empty disables the check
// (loopback-only configurations, see validateHTTPConfig). The next argument is
// the handler for authorized requests.
//
// The returned handler answers 401 with "WWW-Authenticate: Bearer", without
// calling next, for a missing header, a non-Bearer scheme, or a wrong token.
// The scheme match is case-insensitive; the token comparison is constant-time
// and does not leak the token's length.
func bearerAuth(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	want := tokenDigest(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := bearerTokenOf(r.Header.Get("Authorization"))
		gotDigest := tokenDigest(got)
		if !ok || subtle.ConstantTimeCompare(gotDigest[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sessionServers creates one k8s MCP server per MCP session.
type sessionServers struct {
	ctx    context.Context
	opts   k8stools.Options
	logger *slog.Logger
}

// serverForRequest is the Streamable HTTP getServer callback. It returns nil
// (answered by the SDK as 400) after logging why no server could be built.
func (s sessionServers) serverForRequest(*http.Request) *mcp.Server {
	server, err := k8stools.NewServer(s.ctx, s.opts)
	if err != nil {
		s.logger.Error("cannot create session server", "error", err)
		return nil
	}
	return server
}

// newMCPHandler returns the Streamable HTTP handler. Each new MCP session gets
// its own server from k8s.NewServer(ctx, opts), so context state is per session.
//
// The ctx argument is the server lifetime, passed to k8s.NewServer; opts are
// the options for every session's server; sessionTimeout is the idle-session
// expiry; logger receives SDK and session-creation errors (stderr in
// production).
//
// When k8s.NewServer fails, the error is logged and the request is answered by
// the SDK's "no server available" 400. DisableLocalhostProtection is never set,
// so the SDK's Host-header guard stays active on loopback connections.
func newMCPHandler(ctx context.Context, opts k8stools.Options, sessionTimeout time.Duration, logger *slog.Logger) http.Handler {
	servers := sessionServers{ctx: ctx, opts: opts, logger: logger}
	return mcp.NewStreamableHTTPHandler(servers.serverForRequest, &mcp.StreamableHTTPOptions{
		SessionTimeout: sessionTimeout,
		Logger:         logger,
	})
}

// healthz answers the unauthenticated liveness probe.
func healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok"))
}

// newHTTPMux routes /mcp (wrapped in bearerAuth) and GET /healthz (never
// authenticated; answers 200 "ok" and nothing else).
func newHTTPMux(mcpHandler http.Handler, token string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/mcp", bearerAuth(token, mcpHandler))
	mux.HandleFunc("GET /healthz", healthz)
	return mux
}

// shutdownServer stops srv gracefully, waiting up to shutdownGrace for
// in-flight requests and then closing the remaining connections.
func shutdownServer(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
}

// serveHTTP serves handler on ln until ctx is cancelled, then shuts down
// gracefully: stops accepting, waits up to shutdownGrace for in-flight requests,
// then closes remaining connections (open SSE streams) so it always returns.
// It returns nil after a clean shutdown (including context cancellation) and
// the Serve error otherwise.
func serveHTTP(ctx context.Context, ln net.Listener, handler http.Handler) error {
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	shutdownServer(srv)
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// listenTCP binds the HTTP listener; a variable so tests can learn the port
// bound for "127.0.0.1:0".
var listenTCP = func(address string) (net.Listener, error) { return net.Listen("tcp", address) }

// newOperationLogger returns the operation logger for HTTP mode.
//
// The w argument is the destination (os.Stdout in production). The result is a
// text-format slog logger at level Info with the default attribute keys (time,
// level, msg); it is safe for concurrent use.
func newOperationLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

// runHTTPServer binds cfg.Listen and serves the MCP endpoint until ctx is
// cancelled.
//
// The ctx argument is cancelled on SIGINT/SIGTERM; cfg is the validated
// configuration; opts are the k8s.Options for each session's server (the
// operation logger on stdout is set on a local copy). It fails
// on validateHTTPConfig errors (before binding) and on bind failure.
func runHTTPServer(ctx context.Context, cfg httpConfig, opts k8stools.Options) error {
	if err := validateHTTPConfig(cfg); err != nil {
		return err
	}
	ln, err := listenTCP(cfg.Listen)
	if err != nil {
		return fmt.Errorf("cannot listen on %s: %w", cfg.Listen, err)
	}
	opts.OperationLogger = newOperationLogger(os.Stdout)
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	logger.Info("k8s-mcp serving Streamable HTTP", "address", ln.Addr().String(), "path", "/mcp", "auth", cfg.Token != "")
	mux := newHTTPMux(newMCPHandler(ctx, opts, cfg.SessionTimeout, logger), cfg.Token)
	return serveHTTP(ctx, ln, mux)
}
