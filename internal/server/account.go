package server

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"go.icco.me/glanced-api/internal/auth"
)

func (h *handler) accountRoutes(r chi.Router) {
	r.Get("/v1/account", h.account)
	r.Post("/v1/account/password", h.changePassword)
	r.Delete("/v1/account/sessions/{id}", h.revokeSession)
	r.Post("/v1/account/delete", h.deleteAccount)
}

// accountFail answers 403 for a wrong password, so that clients can tell it
// from the 401 of a session that is gone.
func accountFail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials):
		fail(w, r, http.StatusForbidden, "wrong password")
	case errors.Is(err, auth.ErrWeakPassword):
		fail(w, r, http.StatusBadRequest, auth.ErrWeakPassword.Error())
	case errors.Is(err, auth.ErrBadSessionID):
		fail(w, r, http.StatusBadRequest, "invalid id")
	default:
		internal(w, r, err)
	}
}

func (h *handler) account(w http.ResponseWriter, r *http.Request) {
	token := auth.Token(r.Context())
	u, err := auth.UserForToken(r.Context(), h.g, token)
	if errors.Is(err, auth.ErrInvalidCredentials) {
		fail(w, r, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err != nil {
		internal(w, r, err)
		return
	}
	sessions, err := auth.ListSessions(r.Context(), h.g, u.ID, token)
	if err != nil {
		internal(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, r, http.StatusOK, map[string]any{"email": u.Email, "sessions": sessions})
}

func (h *handler) changePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := auth.ChangePassword(r.Context(), h.g, auth.UserID(r.Context()), in.Current, in.New); err != nil {
		accountFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) revokeSession(w http.ResponseWriter, r *http.Request) {
	if err := auth.RevokeSession(r.Context(), h.g, auth.UserID(r.Context()), chi.URLParam(r, "id")); err != nil {
		accountFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) deleteAccount(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := auth.DeleteUser(r.Context(), h.g, auth.UserID(r.Context()), in.Password); err != nil {
		accountFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
