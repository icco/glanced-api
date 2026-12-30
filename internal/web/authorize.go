package web

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"go.icco.me/glanced-api/internal/db"
	"go.icco.me/glanced-api/internal/oauth"
)

// consent is what the approval page shows about the app asking for access.
type consent struct {
	App    string
	UserID string
	Origin string
	Action string
}

// safeNext returns next only when it leads to the approval page, so sign-in
// cannot be used to send people elsewhere.
func safeNext(next string) string {
	if strings.HasPrefix(next, oauth.AuthorizePath+"?") {
		return next
	}
	return ""
}

func afterSignIn(r *http.Request) string {
	if next := safeNext(r.PostFormValue("next")); next != "" {
		return next
	}
	return "/"
}

// authorizeRequest checks the request and the visitor's session, answering
// the request itself when either is missing.
func (h *handler) authorizeRequest(w http.ResponseWriter, r *http.Request) (*oauth.AuthorizeRequest, *db.User, bool) {
	a, err := h.as.ParseAuthorize(r.Context(), r.URL.Query())
	var back *oauth.RedirectError
	switch {
	case errors.Is(err, oauth.ErrUnknownClient):
		http.Error(w, "This app is not registered here. Remove the connection in the app and add it again.", http.StatusBadRequest)
		return nil, nil, false
	case errors.As(err, &back):
		http.Redirect(w, r, back.URL, http.StatusSeeOther)
		return nil, nil, false
	case err != nil:
		h.internal(w, r, err)
		return nil, nil, false
	}
	u, _, ok := h.current(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(oauth.AuthorizePath+"?"+r.URL.RawQuery), http.StatusSeeOther)
		return nil, nil, false
	}
	return a, u, true
}

func (h *handler) authorize(w http.ResponseWriter, r *http.Request) {
	a, u, ok := h.authorizeRequest(w, r)
	if !ok {
		return
	}
	// Browsers apply form-action to the redirect after a form post too.
	csp := w.Header().Get("Content-Security-Policy")
	w.Header().Set("Content-Security-Policy", strings.Replace(csp, "form-action 'self'", "form-action 'self' "+a.RedirectOrigin(), 1))
	h.render(w, r, http.StatusOK, "authorize", view{
		Title:   "Connect an app",
		Email:   u.Email,
		Consent: &consent{App: a.ClientName, UserID: u.ID, Origin: a.RedirectOrigin(), Action: oauth.AuthorizePath + "?" + r.URL.RawQuery},
	})
}

func (h *handler) decide(w http.ResponseWriter, r *http.Request) {
	a, u, ok := h.authorizeRequest(w, r)
	if !ok {
		return
	}
	// Someone who switched accounts since the page loaded must see it again.
	if r.PostFormValue("user") != u.ID {
		http.Redirect(w, r, oauth.AuthorizePath+"?"+r.URL.RawQuery, http.StatusSeeOther) //nolint:gosec // the path is fixed
		return
	}
	if r.PostFormValue("decision") != "allow" {
		http.Redirect(w, r, h.as.Deny(a), http.StatusSeeOther) //nolint:gosec // ParseAuthorize checked the redirect URI against the registration
		return
	}
	to, err := h.as.Approve(r.Context(), a, u.ID)
	if err != nil {
		h.internal(w, r, err)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther) //nolint:gosec // ParseAuthorize checked the redirect URI against the registration
}
