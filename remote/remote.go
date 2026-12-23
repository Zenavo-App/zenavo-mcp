// Package remote serves zenavo-mcp's tools over Streamable HTTP, for the hosted server at https://zenavo.app/mcp that
// MCP clients connect to by address. zenavo-api mounts it: the API authenticates each request (OAuth 2.1) before it gets
// here, and the tools call the same REST API as the local program, held to the same permissions.
package remote

import (
	"net/http"
	"runtime/debug"

	"github.com/Zenavo-App/zenavo-mcp/internal/api"
	"github.com/Zenavo-App/zenavo-mcp/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Session is how the tools reach the REST API for one authenticated request.
type Session struct {
	API   string       // the control plane's origin, e.g. https://zenavo.app
	HTTP  *http.Client // sends the tools' requests
	Token string       // the request's access token
	Scope string       // its permission: read, deploy or full
}

// maxRequest bounds a request body; the largest tool input is one environment variable or a small configuration.
const maxRequest = 1 << 20

// Handler answers MCP requests. It keeps no sessions, so any instance can answer any request and nothing outlives the
// access token that a request carries. The caller must refuse unauthenticated requests before calling it.
func Handler(session func(*http.Request) Session) http.Handler {
	version := moduleVersion()
	schemas := mcp.NewSchemaCache() // tools are registered for every request; their schemas are worked out once
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		in := session(r)
		server := mcp.NewServer(&mcp.Implementation{Name: "zenavo", Title: "Zenavo", Version: version, WebsiteURL: "https://zenavo.app"},
			&mcp.ServerOptions{Instructions: tools.Instructions, SchemaCache: schemas})
		tools.RegisterRemote(server, &api.Client{Base: in.API, Token: in.Token, UserAgent: "zenavo-mcp-remote/" + version, HTTP: in.HTTP}, in.Scope)
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: maxRequest,
		// The localhost check compares Host with the listening address. Behind zenavo-api's reverse proxy they differ,
		// and the API has already checked Host against its own list.
		DisableLocalhostProtection: true,
	})
}

// moduleVersion is the zenavo-mcp release built into the program that serves the tools.
func moduleVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/Zenavo-App/zenavo-mcp" {
				return dep.Version
			}
		}
	}
	return "dev"
}
