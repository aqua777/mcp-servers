package everything

import (
	"context"
	"strconv"
	"strings"

	"github.com/aqua777/mcp-servers/core/pkg/tools/everything/resources"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	textResourcePrefix = "demo://resource/dynamic/text/"
	blobResourcePrefix = "demo://resource/dynamic/blob/"
)

// registerResources exposes the dynamic text and blob demo resource templates.
func registerResources(server *mcp.Server) {
	server.AddResourceTemplate(&mcp.ResourceTemplate{
		Name:        "Dynamic Text Resource",
		URITemplate: textResourcePrefix + "{id}",
		Description: "Plain text resource generated for a positive integer id",
		MIMEType:    "text/plain",
	}, readDynamicResource(textResourcePrefix, resources.TextResource))

	server.AddResourceTemplate(&mcp.ResourceTemplate{
		Name:        "Dynamic Blob Resource",
		URITemplate: blobResourcePrefix + "{id}",
		Description: "Binary resource generated for a positive integer id",
		MIMEType:    "application/octet-stream",
	}, readDynamicResource(blobResourcePrefix, resources.BlobResource))
}

func readDynamicResource(prefix string, build func(uri string, id int) mcp.ResourceContents) mcp.ResourceHandler {
	return func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		uri := req.Params.URI
		id, err := strconv.Atoi(strings.TrimPrefix(uri, prefix))
		if !strings.HasPrefix(uri, prefix) || err != nil || id <= 0 {
			return nil, mcp.ResourceNotFoundError(uri)
		}
		c := build(uri, id)
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{&c}}, nil
	}
}
