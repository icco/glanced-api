package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.icco.me/glanced-api/internal/auth"
)

const newPW = "a much longer passphrase"

type accountBody struct {
	Email    string `json:"email"`
	Sessions []struct {
		ID        string    `json:"id"`
		UserAgent string    `json:"user_agent"`
		CreatedAt time.Time `json:"created_at"`
		Current   bool      `json:"current"`
	} `json:"sessions"`
}

func getAccount(t *testing.T, ts *httptest.Server, token string) accountBody {
	t.Helper()
	res := do(t, ts, http.MethodGet, "/v1/account", token, "")
	if res.code != http.StatusOK {
		t.Fatalf("account = %d %s", res.code, res.body)
	}
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var a accountBody
	res.decode(t, &a)
	return a
}

func otherSessionID(t *testing.T, a accountBody) string {
	t.Helper()
	for _, s := range a.Sessions {
		if !s.Current {
			return s.ID
		}
	}
	t.Fatalf("no other session in %+v", a)
	return ""
}

func pullCode(t *testing.T, ts *httptest.Server, token string) int {
	t.Helper()
	return do(t, ts, http.MethodGet, "/v1/sync/pull", token, "").code
}

func TestAccountShowsEmailAndSessions(t *testing.T) {
	ts, tok := setup(t)
	login(t, ts, "ada@example.com")
	a := getAccount(t, ts, tok)
	if a.Email != "ada@example.com" || len(a.Sessions) != 2 {
		t.Fatalf("account = %+v", a)
	}
	current := 0
	for _, s := range a.Sessions {
		if s.ID == "" || s.UserAgent == "" || s.CreatedAt.IsZero() {
			t.Errorf("session = %+v", s)
		}
		if s.Current {
			current++
		}
	}
	if current != 1 {
		t.Errorf("current sessions = %d, want 1", current)
	}
}

func TestAccountChangePassword(t *testing.T) {
	ts, tok := setup(t)
	res := do(t, ts, http.MethodPost, "/v1/account/password", tok, `{"current":"not the password","new":"`+newPW+`"}`)
	var out map[string]string
	res.decode(t, &out)
	if res.code != http.StatusForbidden || out["error"] != "wrong password" {
		t.Errorf("wrong current = %d %s", res.code, res.body)
	}
	if res := do(t, ts, http.MethodPost, "/v1/account/password", tok, `{"current":"`+pw+`","new":"short"}`); res.code != http.StatusBadRequest {
		t.Errorf("weak new = %d %s", res.code, res.body)
	}
	if res := do(t, ts, http.MethodPost, "/v1/account/password", tok, `{`); res.code != http.StatusBadRequest {
		t.Errorf("bad json = %d %s", res.code, res.body)
	}
	if res := do(t, ts, http.MethodPost, "/v1/account/password", tok, `{"current":"`+pw+`","new":"`+newPW+`"}`); res.code != http.StatusNoContent {
		t.Fatalf("change = %d %s", res.code, res.body)
	}
	if res := do(t, ts, http.MethodPost, "/v1/auth/login", "", `{"email":"ada@example.com","password":"`+pw+`"}`); res.code != http.StatusUnauthorized {
		t.Errorf("old password login = %d", res.code)
	}
	if res := do(t, ts, http.MethodPost, "/v1/auth/login", "", `{"email":"ada@example.com","password":"`+newPW+`"}`); res.code != http.StatusOK {
		t.Errorf("new password login = %d", res.code)
	}
}

func TestAccountRevokeSession(t *testing.T) {
	ts, tok := setup(t)
	phone := login(t, ts, "ada@example.com")
	id := otherSessionID(t, getAccount(t, ts, tok))
	if res := do(t, ts, http.MethodDelete, "/v1/account/sessions/not-hex", tok, ""); res.code != http.StatusBadRequest {
		t.Errorf("bad id = %d %s", res.code, res.body)
	}
	if res := do(t, ts, http.MethodDelete, "/v1/account/sessions/"+id, tok, ""); res.code != http.StatusNoContent {
		t.Fatalf("revoke = %d %s", res.code, res.body)
	}
	if code := pullCode(t, ts, phone); code != http.StatusUnauthorized {
		t.Errorf("revoked session pull = %d", code)
	}
	if a := getAccount(t, ts, tok); len(a.Sessions) != 1 || !a.Sessions[0].Current {
		t.Errorf("sessions after revoke = %+v", a.Sessions)
	}
}

func TestAccountRevokeOtherUsersSession(t *testing.T) {
	ts, tok, g := setupDB(t)
	if _, err := auth.CreateUser(context.Background(), g, "bob@example.com", pw); err != nil {
		t.Fatal(err)
	}
	bob := login(t, ts, "bob@example.com")
	login(t, ts, "bob@example.com")
	id := otherSessionID(t, getAccount(t, ts, bob))
	if res := do(t, ts, http.MethodDelete, "/v1/account/sessions/"+id, tok, ""); res.code != http.StatusNoContent {
		t.Fatalf("revoke = %d %s", res.code, res.body)
	}
	if a := getAccount(t, ts, bob); len(a.Sessions) != 2 {
		t.Errorf("bob's sessions = %+v", a.Sessions)
	}
}

func TestAccountDelete(t *testing.T) {
	ts, tok := setup(t)
	res := do(t, ts, http.MethodPost, "/v1/account/delete", tok, `{"password":"not the password"}`)
	var out map[string]string
	res.decode(t, &out)
	if res.code != http.StatusForbidden || out["error"] != "wrong password" {
		t.Errorf("wrong password = %d %s", res.code, res.body)
	}
	if code := pullCode(t, ts, tok); code != http.StatusOK {
		t.Fatalf("pull after refused delete = %d", code)
	}
	if res := do(t, ts, http.MethodPost, "/v1/account/delete", tok, `{`); res.code != http.StatusBadRequest {
		t.Errorf("bad json = %d %s", res.code, res.body)
	}
	if res := do(t, ts, http.MethodPost, "/v1/account/delete", tok, `{"password":"`+pw+`"}`); res.code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", res.code, res.body)
	}
	if code := pullCode(t, ts, tok); code != http.StatusUnauthorized {
		t.Errorf("pull after delete = %d", code)
	}
	if res := do(t, ts, http.MethodPost, "/v1/auth/login", "", `{"email":"ada@example.com","password":"`+pw+`"}`); res.code != http.StatusUnauthorized {
		t.Errorf("login after delete = %d", res.code)
	}
}

func TestAccountRoutesNeedAuth(t *testing.T) {
	ts, _ := setup(t)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/v1/account"},
		{http.MethodPost, "/v1/account/password"},
		{http.MethodDelete, "/v1/account/sessions/00"},
		{http.MethodPost, "/v1/account/delete"},
	} {
		if res := do(t, ts, c.method, c.path, "", "{}"); res.code != http.StatusUnauthorized {
			t.Errorf("%s %s = %d", c.method, c.path, res.code)
		}
	}
}
