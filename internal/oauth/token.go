package oauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"go.icco.me/glanced-api/internal/db"
)

var (
	errBadClient = errors.New("client authentication failed")
	errBadGrant  = errors.New("the code or refresh token is unknown, used, expired, or for another client")
)

type tokens struct {
	access  string
	refresh string
}

// authClient checks the client's credentials on the token and revoke endpoints.
func (s *Server) authClient(r *http.Request) (*db.OAuthClient, error) {
	id, secret, basic := r.BasicAuth()
	if basic {
		var err1, err2 error
		id, err1 = url.QueryUnescape(id)
		secret, err2 = url.QueryUnescape(secret)
		if err1 != nil || err2 != nil {
			return nil, errBadClient
		}
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	c, err := s.client(r.Context(), id)
	if errors.Is(err, ErrUnknownClient) {
		return nil, errBadClient
	}
	if err != nil {
		return nil, err
	}
	if c.SecretHash != nil && subtle.ConstantTimeCompare([]byte(hash(secret)), []byte(*c.SecretHash)) != 1 {
		return nil, errBadClient
	}
	return c, nil
}

// clientForm parses the form and authenticates the client, answering the
// request itself when either fails.
func (s *Server) clientForm(w http.ResponseWriter, r *http.Request) (*db.OAuthClient, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		oauthError(w, r, http.StatusBadRequest, "invalid_request", "Send a form-encoded body.")
		return nil, false
	}
	c, err := s.authClient(r)
	if errors.Is(err, errBadClient) {
		w.Header().Set("WWW-Authenticate", "Basic")
		oauthError(w, r, http.StatusUnauthorized, "invalid_client", "Client authentication failed.")
		return nil, false
	}
	if err != nil {
		internal(w, r, err)
		return nil, false
	}
	return c, true
}

func pkceOK(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	c, ok := s.clientForm(w, r)
	if !ok {
		return
	}
	if !s.knownResource(r.PostForm.Get("resource")) {
		oauthError(w, r, http.StatusBadRequest, "invalid_target", "Unknown resource.")
		return
	}
	if err := s.purge(r.Context()); err != nil {
		internal(w, r, err)
		return
	}
	var t tokens
	var err error
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		t, err = s.redeem(r.Context(), c, r.PostForm.Get("code"), r.PostForm.Get("redirect_uri"), r.PostForm.Get("code_verifier"))
	case "refresh_token":
		t, err = s.refresh(r.Context(), c, r.PostForm.Get("refresh_token"))
	default:
		oauthError(w, r, http.StatusBadRequest, "unsupported_grant_type", "Use authorization_code or refresh_token.")
		return
	}
	if errors.Is(err, errBadGrant) {
		oauthError(w, r, http.StatusBadRequest, "invalid_grant", errBadGrant.Error())
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"access_token": t.access, "token_type": "Bearer", "expires_in": int(AccessTTL.Seconds()), "refresh_token": t.refresh, "scope": Scope,
	})
}

func (s *Server) purge(ctx context.Context) error {
	for _, m := range []any{&db.OAuthCode{}, &db.OAuthToken{}, &db.OAuthGrant{}} {
		if err := s.DB.WithContext(ctx).Where("expires_at < ?", s.Now()).Delete(m).Error; err != nil {
			return fmt.Errorf("purge %T: %w", m, err)
		}
	}
	return nil
}

func save(tx *gorm.DB, token, kind, grantID string, expires time.Time) error {
	if err := tx.Create(&db.OAuthToken{Hash: hash(token), Kind: kind, GrantID: grantID, ExpiresAt: expires}).Error; err != nil {
		return fmt.Errorf("save %s token: %w", kind, err)
	}
	return nil
}

func successor(key, token string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(token))
	return hex.EncodeToString(m.Sum(nil))
}

// redeem trades a code for tokens. Any attempt uses the code up.
func (s *Server) redeem(ctx context.Context, c *db.OAuthClient, code, redirectURI, verifier string) (tokens, error) {
	var row db.OAuthCode
	res := s.DB.WithContext(ctx).Clauses(clause.Returning{}).Where("hash = ?", hash(code)).Delete(&row)
	if res.Error != nil {
		return tokens{}, fmt.Errorf("load code: %w", res.Error)
	}
	if res.RowsAffected == 0 || row.ClientID != c.ID || row.RedirectURI != redirectURI || !row.ExpiresAt.After(s.Now()) || !pkceOK(verifier, row.CodeChallenge) {
		return tokens{}, errBadGrant
	}
	var t tokens
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.hold(tx, row.UserID, c.ID); err != nil {
			return err
		}
		g := &db.OAuthGrant{ID: hash(rand.Text()), ClientID: c.ID, UserID: row.UserID, ExpiresAt: s.Now().Add(RefreshTTL), CreatedAt: s.Now()}
		if err := tx.Create(g).Error; err != nil {
			return fmt.Errorf("save grant: %w", err)
		}
		t = tokens{access: newSecret(), refresh: newSecret()}
		if err := save(tx, t.access, kindAccess, g.ID, s.Now().Add(AccessTTL)); err != nil {
			return err
		}
		return save(tx, t.refresh, kindRefresh, g.ID, g.ExpiresAt)
	})
	if errors.Is(err, errGone) {
		return tokens{}, errBadGrant
	}
	return t, err
}

// lockRefresh returns a live refresh token of the client with its grant
// locked. Every change to a grant's tokens takes that lock first.
func (s *Server) lockRefresh(tx *gorm.DB, clientID, token string) (db.OAuthToken, error) {
	live := func() *gorm.DB {
		return tx.Where("hash = ? AND kind = ? AND expires_at > ?", hash(token), kindRefresh, s.Now())
	}
	var t db.OAuthToken
	err := live().Take(&t).Error
	if err == nil {
		var g db.OAuthGrant
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND client_id = ? AND user_id IN (SELECT id FROM users)", t.GrantID, clientID).Take(&g).Error
	}
	if err == nil {
		t = db.OAuthToken{}
		err = live().Take(&t).Error
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return t, errBadGrant
	}
	if err != nil {
		return t, fmt.Errorf("load refresh token: %w", err)
	}
	return t, nil
}

// refresh issues a new access token and extends the grant. Public clients
// also get a new refresh token. A replaced token briefly returns the grant's
// current one, so that retries and parallel requests succeed; after that its
// reuse ends the grant.
func (s *Server) refresh(ctx context.Context, c *db.OAuthClient, token string) (tokens, error) {
	t := tokens{access: newSecret(), refresh: token}
	replayed := false
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		old, err := s.lockRefresh(tx, c.ID, token)
		if err != nil {
			return err
		}
		if old.RotatedAt != nil && s.Now().Sub(*old.RotatedAt) > rotationGrace {
			replayed = true
			return deleteGrant(tx, old.GrantID)
		}
		expires := s.Now().Add(RefreshTTL)
		if err := tx.Model(&db.OAuthGrant{}).Where("id = ?", old.GrantID).Update("expires_at", expires).Error; err != nil {
			return fmt.Errorf("extend grant: %w", err)
		}
		if c.SecretHash != nil {
			if err := tx.Model(&old).Update("expires_at", expires).Error; err != nil {
				return fmt.Errorf("extend refresh token: %w", err)
			}
			return save(tx, t.access, kindAccess, old.GrantID, s.Now().Add(AccessTTL))
		}
		if old.RotatedAt == nil {
			old.SuccessorKey = newSecret()
			if err := tx.Model(&old).Updates(map[string]any{"rotated_at": s.Now(), "successor_key": old.SuccessorKey}).Error; err != nil {
				return fmt.Errorf("rotate refresh token: %w", err)
			}
			t.refresh = successor(old.SuccessorKey, token)
			if err := save(tx, t.refresh, kindRefresh, old.GrantID, expires); err != nil {
				return err
			}
		} else {
			for cur := old; cur.RotatedAt != nil; {
				t.refresh = successor(cur.SuccessorKey, t.refresh)
				if cur, err = s.lockRefresh(tx, c.ID, t.refresh); err != nil {
					return err
				}
			}
		}
		return save(tx, t.access, kindAccess, old.GrantID, s.Now().Add(AccessTTL))
	})
	if err != nil {
		return tokens{}, err
	}
	if replayed {
		return tokens{}, errBadGrant
	}
	return t, nil
}

// deleteGrant must run in a transaction. Deleting the grant first takes its
// lock, so the token delete also sees tokens from a refresh that was running.
func deleteGrant(tx *gorm.DB, id string) error {
	if err := tx.Where("id = ?", id).Delete(&db.OAuthGrant{}).Error; err != nil {
		return fmt.Errorf("delete grant: %w", err)
	}
	if err := tx.Where("grant_id = ?", id).Delete(&db.OAuthToken{}).Error; err != nil {
		return fmt.Errorf("delete tokens: %w", err)
	}
	return nil
}

// revoke ends a token. Revoking a refresh token ends its whole grant.
func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	c, ok := s.clientForm(w, r)
	if !ok {
		return
	}
	g := s.DB.WithContext(r.Context())
	var t db.OAuthToken
	err := g.Where("hash = ? AND grant_id IN (SELECT id FROM oauth_grants WHERE client_id = ?)", hash(r.PostForm.Get("token")), c.ID).Take(&t).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		err = nil
	case err == nil && t.Kind == kindRefresh:
		err = g.Transaction(func(tx *gorm.DB) error { return deleteGrant(tx, t.GrantID) })
	case err == nil:
		err = g.Where("hash = ?", t.Hash).Delete(&db.OAuthToken{}).Error
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}
