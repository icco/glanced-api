package oauth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"gorm.io/gorm"

	"go.icco.me/glanced-api/internal/db"
)

// ErrUnknownClient is returned for a client or redirect URI that is not
// registered. The user must not be redirected.
var ErrUnknownClient = errors.New("unknown client or redirect_uri")

// RedirectError is a bad authorization request that the client should hear
// about by sending the user to URL.
type RedirectError struct {
	URL    string
	Reason string
}

func (e *RedirectError) Error() string { return e.Reason }

// AuthorizeRequest is a checked authorization request awaiting approval.
type AuthorizeRequest struct {
	ClientID      string
	ClientName    string
	RedirectURI   string
	State         string
	CodeChallenge string
}

// RedirectOrigin is the scheme and host the user returns to.
func (a *AuthorizeRequest) RedirectOrigin() string {
	u, err := url.Parse(a.RedirectURI)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

var challengeRE = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// ParseAuthorize checks the query of an authorization request. It returns
// ErrUnknownClient or a *RedirectError when the request is bad.
func (s *Server) ParseAuthorize(ctx context.Context, q url.Values) (*AuthorizeRequest, error) {
	c, err := s.client(ctx, q.Get("client_id"))
	if err != nil {
		return nil, err
	}
	redirect, ok := registeredRedirect(c.RedirectURIs, q.Get("redirect_uri"))
	if !ok {
		return nil, ErrUnknownClient
	}
	a := &AuthorizeRequest{ClientID: c.ID, ClientName: c.Name, RedirectURI: redirect, State: q.Get("state"), CodeChallenge: q.Get("code_challenge")}
	switch {
	case q.Get("response_type") != "code":
		return nil, s.refuse(a, "unsupported_response_type", "Only response_type=code is supported.")
	case q.Get("code_challenge_method") != "S256" || !challengeRE.MatchString(a.CodeChallenge):
		return nil, s.refuse(a, "invalid_request", "PKCE with code_challenge_method=S256 is required.")
	case !grantable(q.Get("scope")):
		return nil, s.refuse(a, "invalid_scope", "The only scope is "+Scope+".")
	case !s.knownResource(q.Get("resource")):
		return nil, s.refuse(a, "invalid_target", "Unknown resource.")
	}
	return a, nil
}

// grantable accepts requests that name Scope among others, since clients add
// scopes such as offline_access. The token response says what was granted.
func grantable(scope string) bool {
	f := strings.Fields(scope)
	return len(f) == 0 || slices.Contains(f, Scope)
}

func (s *Server) knownResource(r string) bool {
	return r == "" || r == s.ResourceURL() || r == s.BaseURL || r == s.BaseURL+"/"
}

func (s *Server) back(a *AuthorizeRequest, params url.Values) string {
	u, err := url.Parse(a.RedirectURI)
	if err != nil {
		return s.BaseURL
	}
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	if a.State != "" {
		q.Set("state", a.State)
	}
	q.Set("iss", s.BaseURL)
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *Server) refuse(a *AuthorizeRequest, kind, desc string) *RedirectError {
	return &RedirectError{URL: s.back(a, url.Values{"error": {kind}, "error_description": {desc}}), Reason: desc}
}

// Deny returns where to send a user who refused.
func (s *Server) Deny(a *AuthorizeRequest) string {
	return s.refuse(a, "access_denied", "The request was denied.").URL
}

// Approve issues a code for userID and returns where to send the user.
func (s *Server) Approve(ctx context.Context, a *AuthorizeRequest, userID string) (string, error) {
	code := newSecret()
	row := &db.OAuthCode{Hash: hash(code), ClientID: a.ClientID, UserID: userID, RedirectURI: a.RedirectURI, CodeChallenge: a.CodeChallenge, ExpiresAt: s.Now().Add(codeTTL)}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.hold(tx, userID, a.ClientID); err != nil {
			return err
		}
		return tx.Create(row).Error
	})
	if err != nil {
		return "", fmt.Errorf("save code: %w", err)
	}
	return s.back(a, url.Values{"code": {code}}), nil
}
