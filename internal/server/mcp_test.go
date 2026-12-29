package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"

	"go.icco.me/glanced-api/internal/server"
)

func TestMCPNeedsToken(t *testing.T) {
	h := server.NewWithMCP(nil, zap.NewNop(), "https://glanced.example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", strings.NewReader("{}")))
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Header().Get("WWW-Authenticate"), "https://glanced.example.com/.well-known/oauth-protected-resource/mcp") {
		t.Errorf("no token = %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
}

func TestMCPOffWithoutBaseURL(t *testing.T) {
	ts, token := setup(t)
	for _, p := range []string{"/mcp", "/oauth/authorize", "/.well-known/oauth-authorization-server"} {
		if res := do(t, ts, http.MethodGet, p, token, ""); res.code != http.StatusNotFound {
			t.Errorf("%s = %d", p, res.code)
		}
	}
}
