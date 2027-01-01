// Package oauth is a small OAuth 2.1 authorization server for MCP clients:
// discovery, dynamic client registration, PKCE, refresh, and revocation. The
// web package owns the sign-in and approval pages.
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"go.icco.me/gutil/logging"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"go.icco.me/glanced-api/internal/db"
)

// Scope is the only scope this server grants.
const Scope = "cards"

// AuthorizePath is where the web package serves the approval page.
const AuthorizePath = "/oauth/authorize"

// Token lifetimes. Each use of a refresh token extends its grant.
const (
	AccessTTL     = time.Hour
	RefreshTTL    = 90 * 24 * time.Hour
	codeTTL       = 5 * time.Minute
	rotationGrace = 30 * time.Second
)

const (
	kindAccess  = "access"
	kindRefresh = "refresh"
	maxBody     = 64 << 10
)

// Server issues and checks tokens for the MCP endpoint at BaseURL.
type Server struct {
	DB      *gorm.DB
	BaseURL string
	Now     func() time.Time
}

// New returns a Server for the public address baseURL, without a trailing slash.
func New(g *gorm.DB, baseURL string) *Server {
	return &Server{DB: g, BaseURL: baseURL, Now: time.Now}
}

// ResourceURL is the MCP endpoint that tokens are for.
func (s *Server) ResourceURL() string { return s.BaseURL + "/mcp" }

// ResourceMetadataURL is where the MCP endpoint's metadata lives.
func (s *Server) ResourceMetadataURL() string {
	return s.BaseURL + "/.well-known/oauth-protected-resource/mcp"
}

// Routes mounts discovery, token, and revocation. Registration is separate so
// that the caller can rate limit it.
func (s *Server) Routes(r chi.Router) {
	prm := auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource: s.ResourceURL(), AuthorizationServers: []string{s.BaseURL}, ScopesSupported: []string{Scope},
		BearerMethodsSupported: []string{"header"}, ResourceName: "Glanced",
	})
	r.Method(http.MethodGet, "/.well-known/oauth-protected-resource", prm)
	r.Method(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", prm)
	r.Get("/.well-known/oauth-authorization-server", s.metadata)
	r.Post("/oauth/token", s.token)
	r.Post("/oauth/revoke", s.revoke)
}

func (s *Server) metadata(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	methods := []string{"none", "client_secret_post", "client_secret_basic"}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"issuer":                                         s.BaseURL,
		"authorization_endpoint":                         s.BaseURL + AuthorizePath,
		"token_endpoint":                                 s.BaseURL + "/oauth/token",
		"registration_endpoint":                          s.BaseURL + "/oauth/register",
		"revocation_endpoint":                            s.BaseURL + "/oauth/revoke",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          methods,
		"revocation_endpoint_auth_methods_supported":     methods,
		"scopes_supported":                               []string{Scope},
		"authorization_response_iss_parameter_supported": true,
	})
}

// Verify checks a bearer token on the MCP endpoint.
func (s *Server) Verify(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
	var row struct {
		UserID    string
		ExpiresAt time.Time
	}
	res := s.DB.WithContext(ctx).Table("oauth_tokens AS t").
		Select("g.user_id, t.expires_at").
		Joins("JOIN oauth_grants g ON g.id = t.grant_id").
		Joins("JOIN users u ON u.id = g.user_id").
		Where("t.hash = ? AND t.kind = ? AND t.expires_at > ?", hash(token), kindAccess, s.Now()).
		Limit(1).Scan(&row)
	if res.Error != nil {
		logging.FromContext(ctx).Errorw("look up mcp token", "error", res.Error)
		return nil, errors.New("internal error")
	}
	if res.RowsAffected == 0 {
		return nil, auth.ErrInvalidToken
	}
	return &auth.TokenInfo{UserID: row.UserID, Scopes: []string{Scope}, Expiration: row.ExpiresAt}, nil
}

func (s *Server) client(ctx context.Context, id string) (*db.OAuthClient, error) {
	var c db.OAuthClient
	err := s.DB.WithContext(ctx).Where("id = ?", id).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrUnknownClient
	}
	if err != nil {
		return nil, fmt.Errorf("load client: %w", err)
	}
	return &c, nil
}

// errGone is returned when the user or client no longer exists.
var errGone = errors.New("user or client is gone")

// hold keeps the user and client from being deleted until tx ends, so that
// nothing is stored for either once it is gone. Marking the client used makes
// a waiting cleanup check it again and keep it.
func (s *Server) hold(tx *gorm.DB, userID, clientID string) error {
	var u db.User
	err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id").Where("id = ?", userID).Take(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errGone
	}
	if err != nil {
		return fmt.Errorf("lock user: %w", err)
	}
	res := tx.Model(&db.OAuthClient{}).Where("id = ?", clientID).Update("last_used_at", s.Now())
	if res.Error != nil {
		return fmt.Errorf("mark client used: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return errGone
	}
	return nil
}

func newSecret() string { return rand.Text() + rand.Text() }

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func writeJSON(w http.ResponseWriter, r *http.Request, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		logging.FromContext(r.Context()).Warnw("write oauth response", "error", err)
	}
}

func oauthError(w http.ResponseWriter, r *http.Request, code int, kind, desc string) {
	writeJSON(w, r, code, map[string]string{"error": kind, "error_description": desc})
}

func internal(w http.ResponseWriter, r *http.Request, err error) {
	logging.FromContext(r.Context()).Errorw("oauth request failed", "error", err)
	oauthError(w, r, http.StatusInternalServerError, "server_error", "Something went wrong. Try again.")
}
