package everything

import (
	"context"
	_ "embed"
	"strings"
	"sync"

	"github.com/aqua777/mcp-servers/common"
	"github.com/aqua777/mcp-servers/core/pkg/runtime"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed instructions.md
var serverInstructions string

func init() {
	runtime.Register(common.MCP_Everything, NewServer)
}

// Options configures the Everything server.
type Options struct {
	GzipMaxFetchSize       int
	GzipMaxFetchTimeMillis int
	GzipAllowedDomains     string
}

// NewServer builds the Everything MCP server: demo tools, prompts and dynamic
// resources, plus simulated logging / resource-update notifications that start
// for every client session on its first request.
func NewServer(ctx context.Context, opts any) (*mcp.Server, error) {
	_ = ctx

	var server *mcp.Server
	server = mcp.NewServer(&mcp.Implementation{
		Name:    "mcp-everything",
		Version: "2.0.0",
	}, &mcp.ServerOptions{
		Instructions: serverInstructions,
		// The SDK tracks subscriptions itself; the handlers only enable the capability.
		SubscribeHandler:   func(context.Context, *mcp.SubscribeRequest) error { return nil },
		UnsubscribeHandler: func(context.Context, *mcp.UnsubscribeRequest) error { return nil },
	})
	// Start the simulations on the first request of every session. The
	// notifications/initialized hook is not used because newer protocol versions
	// do not send it.
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if ss, ok := req.GetSession().(*mcp.ServerSession); ok {
				startSessionSimulations(server, ss)
			}
			return next(ctx, method, req)
		}
	})

	registerTools(server)
	registerMoreTools(server)
	registerGetRootsListTool(server)
	registerTriggerElicitationRequestTool(server)
	registerTriggerSamplingRequestTool(server)
	registerGZipFileAsResourceTool(server)
	registerPrompts(server)
	registerResources(server)

	if o, ok := opts.(Options); ok {
		applyGzipOptions(o)
	}

	return server, nil
}

var (
	simulatedSessions   = make(map[*mcp.ServerSession]struct{})
	simulatedSessionsMu sync.Mutex
)

// startSessionSimulations starts the simulated notifications for a session (once)
// and stops them when the session ends.
func startSessionSimulations(server *mcp.Server, session *mcp.ServerSession) {
	simulatedSessionsMu.Lock()
	if _, started := simulatedSessions[session]; started {
		simulatedSessionsMu.Unlock()
		return
	}
	simulatedSessions[session] = struct{}{}
	simulatedSessionsMu.Unlock()

	id := session.ID()
	BeginSimulatedLogging(server, id)
	BeginSimulatedResourceUpdates(server, id)
	go func() {
		_ = session.Wait()
		simulatedSessionsMu.Lock()
		delete(simulatedSessions, session)
		simulatedSessionsMu.Unlock()
		StopSimulatedLogging(id)
		StopSimulatedResourceUpdates(id)
	}()
}

// applyGzipOptions overrides the gzip tool limits with explicitly configured values.
func applyGzipOptions(o Options) {
	if o.GzipMaxFetchSize > 0 {
		gzipMaxFetchSize = o.GzipMaxFetchSize
	}
	if o.GzipMaxFetchTimeMillis > 0 {
		gzipMaxFetchTimeMillis = o.GzipMaxFetchTimeMillis
	}
	if o.GzipAllowedDomains != "" {
		gzipAllowedDomains = gzipAllowedDomains[:0]
		for _, d := range strings.Split(o.GzipAllowedDomains, ",") {
			if t := strings.TrimSpace(d); t != "" {
				gzipAllowedDomains = append(gzipAllowedDomains, strings.ToLower(t))
			}
		}
	}
}
