package oauth

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.icco.me/glanced-api/internal/db"
)

// redirectHosts are where Gemini and Claude send people back to.
var redirectHosts = []string{
	"oauth-redirect.googleusercontent.com",
	"oauth-redirect-sandbox.googleusercontent.com",
	"oauth-redirect-test.googleusercontent.com",
	"claude.ai",
	"claude.com",
}

const (
	maxRedirectLen = 512
	// unusedClientTTL is how long a registration without grants is kept.
	unusedClientTTL = 90 * 24 * time.Hour
)

// loopback leaves out [::1] because the approval page's form-action policy
// cannot name an IPv6 host, so browsers would block the redirect.
func loopback(u *url.URL) bool {
	return u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")
}

func allowedRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxRedirectLen || u.Fragment != "" || u.User != nil {
		return false
	}
	return loopback(u) || (u.Scheme == "https" && u.Port() == "" && slices.Contains(redirectHosts, u.Hostname()))
}

// registeredRedirect returns the client's registered redirect URI that raw
// names. Loopback URIs may use any port, since native apps pick a free one.
func registeredRedirect(registered []string, raw string) (string, bool) {
	if !allowedRedirect(raw) {
		return "", false
	}
	if i := slices.Index(registered, raw); i >= 0 {
		return registered[i], true
	}
	u, err := url.Parse(raw)
	if err != nil || !loopback(u) {
		return "", false
	}
	for _, reg := range registered {
		v, err := url.Parse(reg)
		if err != nil || !loopback(v) {
			continue
		}
		v.Host = v.Hostname()
		if u.Port() != "" {
			port, err := strconv.ParseUint(u.Port(), 10, 16)
			if err != nil {
				return "", false
			}
			v.Host += ":" + strconv.FormatUint(port, 10)
		}
		if to := v.String(); to == raw {
			return to, true
		}
	}
	return "", false
}

func cleanName(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s))
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60])
	}
	if s == "" {
		return "Unnamed app"
	}
	return s
}

// Register is the dynamic client registration endpoint (RFC 7591).
func (s *Server) Register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RedirectURIs []string `json:"redirect_uris"`
		ClientName   string   `json:"client_name"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&in); err != nil {
		oauthError(w, r, http.StatusBadRequest, "invalid_client_metadata", "Send JSON client metadata.")
		return
	}
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > 10 {
		oauthError(w, r, http.StatusBadRequest, "invalid_redirect_uri", "Send 1 to 10 redirect_uris.")
		return
	}
	for _, u := range in.RedirectURIs {
		if !allowedRedirect(u) {
			oauthError(w, r, http.StatusBadRequest, "invalid_redirect_uri", "This server only redirects to known MCP clients and loopback addresses.")
			return
		}
	}
	if in.AuthMethod == "" {
		in.AuthMethod = "client_secret_basic"
	}
	if !slices.Contains([]string{"none", "client_secret_post", "client_secret_basic"}, in.AuthMethod) {
		oauthError(w, r, http.StatusBadRequest, "invalid_client_metadata", "Unsupported token_endpoint_auth_method.")
		return
	}
	c := &db.OAuthClient{ID: rand.Text(), Name: cleanName(in.ClientName), RedirectURIs: in.RedirectURIs, AuthMethod: in.AuthMethod, CreatedAt: s.Now(), LastUsedAt: s.Now()}
	out := map[string]any{
		"client_id": c.ID, "client_id_issued_at": c.CreatedAt.Unix(), "client_name": c.Name, "redirect_uris": c.RedirectURIs,
		"token_endpoint_auth_method": c.AuthMethod, "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "scope": Scope,
	}
	if c.AuthMethod != "none" {
		secret := newSecret()
		h := hash(secret)
		c.SecretHash = &h
		out["client_secret"], out["client_secret_expires_at"] = secret, 0
	}
	err := s.DB.WithContext(r.Context()).Where("last_used_at < ?", s.Now().Add(-unusedClientTTL)).
		Where("id NOT IN (SELECT client_id FROM oauth_grants WHERE expires_at > ?)", s.Now()).
		Delete(&db.OAuthClient{}).Error
	if err != nil {
		internal(w, r, fmt.Errorf("purge clients: %w", err))
		return
	}
	if err := s.DB.WithContext(r.Context()).Create(c).Error; err != nil {
		internal(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusCreated, out)
}
