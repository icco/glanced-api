package server_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.uber.org/zap"

	"go.icco.me/glanced-api/internal/server"
)

// TestContentSecurityPolicy asserts API and page routes send the CSP and no HSTS.
func TestContentSecurityPolicy(t *testing.T) {
	h := server.New(nil, zap.NewNop())
	for _, path := range []string{"/healthz", "/login", "/signup", "/v1/sync/pull"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://glanced.example.com"+path, nil))
		if got := rec.Header().Get("Content-Security-Policy"); got != server.CSP {
			t.Errorf("%s: Content-Security-Policy = %q, want %q", path, got, server.CSP)
		}
		if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
			t.Errorf("%s: Strict-Transport-Security = %q, want empty", path, got)
		}
	}
}
