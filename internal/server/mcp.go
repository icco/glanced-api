package server

import (
	"net/http"
	"runtime/debug"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/httprate"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"

	"go.icco.me/glanced-api/internal/oauth"
	"go.icco.me/glanced-api/internal/tools"
	"go.icco.me/glanced-api/internal/web"
)

const registrationsPerHour = 60

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "dev"
}

func mcpRoutes(r chi.Router, g *gorm.DB, as *oauth.Server) {
	m := mcp.NewServer(&mcp.Implementation{Name: "glanced", Version: version()}, &mcp.ServerOptions{Instructions: tools.Instructions})
	tools.Register(m, g)
	// Every request needs a bearer token, so DNS rebinding gains nothing, and the check breaks proxies on the same host.
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return m }, &mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true})
	protect := auth.RequireBearerToken(as.Verify, &auth.RequireBearerTokenOptions{ResourceMetadataURL: as.ResourceMetadataURL(), Scopes: []string{oauth.Scope}})
	r.Handle("/mcp", protect(http.MaxBytesHandler(stream, maxBody)))
	as.Routes(r)
	r.With(httprate.LimitBy(registrationsPerHour, time.Hour, web.ClientIP)).Post("/oauth/register", as.Register)
}
