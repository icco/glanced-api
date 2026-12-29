package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"go.icco.me/glanced-api/internal/auth"
	"go.icco.me/glanced-api/internal/db"
	"go.icco.me/glanced-api/internal/dbtest"
	"go.icco.me/glanced-api/internal/server"
)

const (
	claudeRedirect = "https://claude.ai/api/mcp/auth_callback"
	verifier       = "analytical-engine-analytical-engine-analytical-engine"
)

type mcpEnv struct {
	g      *gorm.DB
	url    string
	client *http.Client
}

func mcpSetup(t *testing.T) *mcpEnv {
	t.Helper()
	g := dbtest.New(t)
	if _, err := auth.CreateUser(t.Context(), g, "ada@example.com", pw); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(nil)
	base := "https://" + ts.Listener.Addr().String()
	ts.Config.Handler = server.NewWithMCP(g, zap.NewNop(), base)
	ts.StartTLS()
	t.Cleanup(ts.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := ts.Client()
	c.Jar = jar
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &mcpEnv{g: g, url: base, client: c}
}

func (e *mcpEnv) send(t *testing.T, method, path, contentType, token, body string) result {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, e.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return result{code: resp.StatusCode, body: b, header: resp.Header}
}

func (e *mcpEnv) form(t *testing.T, path string, v url.Values) result {
	t.Helper()
	return e.send(t, http.MethodPost, path, "application/x-www-form-urlencoded", "", v.Encode())
}

func (e *mcpEnv) register(t *testing.T, redirect, method string) (id, secret string) {
	t.Helper()
	res := e.send(t, http.MethodPost, "/oauth/register", "application/json", "", `{"client_name":"Claude","redirect_uris":["`+redirect+`"],"token_endpoint_auth_method":"`+method+`"}`)
	if res.code != http.StatusCreated {
		t.Fatalf("register = %d %s", res.code, res.body)
	}
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	res.decode(t, &out)
	return out.ClientID, out.ClientSecret
}

func authorizePath(id, redirect string) string {
	sum := sha256.Sum256([]byte(verifier))
	return "/oauth/authorize?" + url.Values{
		"response_type": {"code"}, "client_id": {id}, "redirect_uri": {redirect}, "state": {"xyz&1"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
	}.Encode()
}

func (e *mcpEnv) signIn(t *testing.T) {
	t.Helper()
	if res := e.form(t, "/login", url.Values{"email": {"ada@example.com"}, "password": {pw}}); res.code != http.StatusSeeOther {
		t.Fatalf("login = %d", res.code)
	}
}

func (e *mcpEnv) decide(t *testing.T, path, decision string) url.Values {
	t.Helper()
	res := e.form(t, path, url.Values{"decision": {decision}})
	u, err := url.Parse(res.header.Get("Location"))
	if err != nil || res.code != http.StatusSeeOther || u.Query().Get("iss") != e.url || u.Query().Get("state") != "xyz&1" {
		t.Fatalf("%s = %d %q", decision, res.code, res.header.Get("Location"))
	}
	return u.Query()
}

type tokenReply struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Error   string `json:"error"`
}

func (e *mcpEnv) token(t *testing.T, v url.Values) (int, tokenReply) {
	t.Helper()
	res := e.form(t, "/oauth/token", v)
	var out tokenReply
	res.decode(t, &out)
	return res.code, out
}

// connect approves a new client and returns its credentials and tokens.
func (e *mcpEnv) connect(t *testing.T, method string) (url.Values, tokenReply) {
	t.Helper()
	id, secret := e.register(t, claudeRedirect, method)
	code := e.decide(t, authorizePath(id, claudeRedirect), "allow").Get("code")
	creds := url.Values{"client_id": {id}}
	if secret != "" {
		creds.Set("client_secret", secret)
	}
	st, tok := e.token(t, with(creds, "grant_type", "authorization_code", "code", code, "redirect_uri", claudeRedirect, "code_verifier", verifier))
	if st != http.StatusOK || tok.Access == "" || tok.Refresh == "" {
		t.Fatalf("token = %d %+v", st, tok)
	}
	return creds, tok
}

func with(v url.Values, kv ...string) url.Values {
	out := url.Values{}
	for k, s := range v {
		out[k] = s
	}
	for i := 0; i < len(kv); i += 2 {
		out.Set(kv[i], kv[i+1])
	}
	return out
}

func (e *mcpEnv) mcpStatus(t *testing.T, token string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.url+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode
}

func TestMCPDiscovery(t *testing.T) {
	e := mcpSetup(t)
	res := e.send(t, http.MethodPost, "/mcp", "application/json", "", `{}`)
	if res.code != http.StatusUnauthorized || !strings.Contains(res.header.Get("WWW-Authenticate"), `resource_metadata="`+e.url+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Errorf("no token = %d %q", res.code, res.header.Get("WWW-Authenticate"))
	}
	var prm struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
	}
	e.send(t, http.MethodGet, "/.well-known/oauth-protected-resource/mcp", "", "", "").decode(t, &prm)
	if prm.Resource != e.url+"/mcp" || len(prm.Servers) != 1 || prm.Servers[0] != e.url {
		t.Errorf("resource metadata = %+v", prm)
	}
	var meta map[string]any
	e.send(t, http.MethodGet, "/.well-known/oauth-authorization-server", "", "", "").decode(t, &meta)
	if meta["issuer"] != e.url || meta["authorization_endpoint"] != e.url+"/oauth/authorize" {
		t.Errorf("server metadata = %v", meta)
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

func TestOAuthSignInAndApprove(t *testing.T) {
	e := mcpSetup(t)
	id, _ := e.register(t, claudeRedirect, "none")
	path := authorizePath(id, claudeRedirect)

	res := e.send(t, http.MethodGet, path, "", "", "")
	login, err := url.Parse(res.header.Get("Location"))
	if err != nil || res.code != http.StatusSeeOther || login.Path != "/login" || login.Query().Get("next") != path {
		t.Fatalf("signed out = %d %q", res.code, res.header.Get("Location"))
	}
	page := e.send(t, http.MethodGet, login.String(), "", "", "")
	if !strings.Contains(string(page.body), `name="next"`) || !strings.Contains(string(page.body), `/signup?next=%2foauth`) {
		t.Errorf("login page drops next: %s", page.body)
	}
	res = e.form(t, "/login", url.Values{"email": {"ada@example.com"}, "password": {pw}, "next": {path}})
	if res.code != http.StatusSeeOther || res.header.Get("Location") != path {
		t.Fatalf("after login = %d %q", res.code, res.header.Get("Location"))
	}

	page = e.send(t, http.MethodGet, path, "", "", "")
	for _, want := range []string{"Claude", "ada@example.com", "https://claude.ai"} {
		if !strings.Contains(string(page.body), want) {
			t.Errorf("approval page lacks %q", want)
		}
	}
	if csp := page.header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' https://claude.ai;") {
		t.Errorf("approval page csp = %q", csp)
	}
	action := regexp.MustCompile(`action="([^"]+)"`).FindStringSubmatch(string(page.body))
	if action == nil || strings.ReplaceAll(action[1], "&amp;", "&") != path {
		t.Errorf("form action = %v, want %q", action, path)
	}

	if q := e.decide(t, path, "deny"); q.Get("error") != "access_denied" || q.Get("code") != "" {
		t.Errorf("deny = %v", q)
	}
	if q := e.decide(t, path, "allow"); q.Get("code") == "" {
		t.Errorf("allow = %v", q)
	}
}

func TestLoginIgnoresForeignNext(t *testing.T) {
	e := mcpSetup(t)
	for _, next := range []string{"https://evil.example/", "//evil.example/oauth/authorize?", "/account"} {
		res := e.form(t, "/login", url.Values{"email": {"ada@example.com"}, "password": {pw}, "next": {next}})
		if res.header.Get("Location") != "/" {
			t.Errorf("next %q went to %q", next, res.header.Get("Location"))
		}
	}
}

func TestApproveRejectsCrossSitePost(t *testing.T) {
	e := mcpSetup(t)
	e.signIn(t)
	id, _ := e.register(t, claudeRedirect, "none")
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.url+authorizePath(id, claudeRedirect), strings.NewReader("decision=allow"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site approve = %d", resp.StatusCode)
	}
}

func TestOAuthBadRequests(t *testing.T) {
	e := mcpSetup(t)
	e.signIn(t)
	for _, body := range []string{
		`nope`, `{"redirect_uris":[]}`,
		`{"redirect_uris":["https://evil.example/cb"]}`,
		`{"redirect_uris":["https://claude.ai/cb#x"]}`,
		`{"redirect_uris":["https://claude.ai@evil.example/cb"]}`,
		`{"redirect_uris":["https://claude.ai/cb"],"token_endpoint_auth_method":"private_key_jwt"}`,
	} {
		if res := e.send(t, http.MethodPost, "/oauth/register", "application/json", "", body); res.code != http.StatusBadRequest {
			t.Errorf("register %s = %d", body, res.code)
		}
	}
	id, _ := e.register(t, claudeRedirect, "none")
	for name, path := range map[string]string{
		"unknown client":   authorizePath("nobody", claudeRedirect),
		"foreign redirect": authorizePath(id, "https://claude.ai/other"),
	} {
		if res := e.send(t, http.MethodGet, path, "", "", ""); res.code != http.StatusBadRequest || res.header.Get("Location") != "" {
			t.Errorf("%s = %d %q", name, res.code, res.header.Get("Location"))
		}
	}
	for extra, want := range map[string]string{
		"&resource=https%3A%2F%2Felsewhere.example%2Fmcp": "invalid_target",
	} {
		loc := e.send(t, http.MethodGet, authorizePath(id, claudeRedirect)+extra, "", "", "").header.Get("Location")
		if !strings.HasPrefix(loc, claudeRedirect) || !strings.Contains(loc, "error="+want) {
			t.Errorf("%s -> %q", extra, loc)
		}
	}
	plain := strings.Replace(authorizePath(id, claudeRedirect), "S256", "plain", 1)
	if loc := e.send(t, http.MethodGet, plain, "", "", "").header.Get("Location"); !strings.Contains(loc, "error=invalid_request") {
		t.Errorf("plain pkce -> %q", loc)
	}
}

func TestLoopbackClientMayChangePort(t *testing.T) {
	e := mcpSetup(t)
	e.signIn(t)
	id, _ := e.register(t, "http://127.0.0.1:19876/cb", "none")
	if q := e.decide(t, authorizePath(id, "http://127.0.0.1:40123/cb"), "allow"); q.Get("code") == "" {
		t.Errorf("other port = %v", q)
	}
	if res := e.send(t, http.MethodGet, authorizePath(id, "http://127.0.0.1:19876/other"), "", "", ""); res.code != http.StatusBadRequest {
		t.Errorf("other path = %d", res.code)
	}
}

func TestCodeIsBoundAndSingleUse(t *testing.T) {
	e := mcpSetup(t)
	e.signIn(t)
	id, _ := e.register(t, claudeRedirect, "none")
	other, _ := e.register(t, claudeRedirect, "none")
	good := url.Values{"grant_type": {"authorization_code"}, "client_id": {id}, "redirect_uri": {claudeRedirect}, "code_verifier": {verifier}}
	for name, form := range map[string]url.Values{
		"wrong verifier": with(good, "code_verifier", strings.Repeat("a", 43)),
		"wrong redirect": with(good, "redirect_uri", "https://claude.ai/other"),
		"wrong client":   with(good, "client_id", other),
	} {
		code := e.decide(t, authorizePath(id, claudeRedirect), "allow").Get("code")
		if st, out := e.token(t, with(form, "code", code)); st != http.StatusBadRequest || out.Error != "invalid_grant" {
			t.Errorf("%s = %d %+v", name, st, out)
		}
		if st, _ := e.token(t, with(good, "code", code)); st != http.StatusBadRequest {
			t.Errorf("%s: code survived a failed attempt: %d", name, st)
		}
	}
}

func TestTokensStayInTheirLane(t *testing.T) {
	e := mcpSetup(t)
	e.signIn(t)
	_, tok := e.connect(t, "none")
	if st := e.mcpStatus(t, tok.Access); st != http.StatusOK {
		t.Errorf("access token on /mcp = %d", st)
	}
	if st := e.mcpStatus(t, tok.Refresh); st != http.StatusUnauthorized {
		t.Errorf("refresh token on /mcp = %d", st)
	}
	session, err := auth.Login(t.Context(), e.g, "ada@example.com", pw)
	if err != nil {
		t.Fatal(err)
	}
	if st := e.mcpStatus(t, session); st != http.StatusUnauthorized {
		t.Errorf("session token on /mcp = %d", st)
	}
	if res := e.send(t, http.MethodGet, "/v1/account", "", tok.Access, ""); res.code != http.StatusUnauthorized {
		t.Errorf("mcp token on /v1/account = %d", res.code)
	}
	if err := e.g.Model(&db.OAuthToken{}).Where("kind = 'access'").Update("expires_at", time.Now().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if st := e.mcpStatus(t, tok.Access); st != http.StatusUnauthorized {
		t.Errorf("expired token on /mcp = %d", st)
	}
}

func TestPublicRefreshRotates(t *testing.T) {
	e := mcpSetup(t)
	e.signIn(t)
	creds, first := e.connect(t, "none")
	refresh := func(tok string) (int, tokenReply) {
		return e.token(t, with(creds, "grant_type", "refresh_token", "refresh_token", tok))
	}
	st, second := refresh(first.Refresh)
	if st != http.StatusOK || second.Refresh == first.Refresh || e.mcpStatus(t, second.Access) != http.StatusOK {
		t.Fatalf("refresh = %d %+v", st, second)
	}
	if st, _ := refresh(first.Refresh); st != http.StatusOK {
		t.Errorf("retry within the grace period = %d", st)
	}
	if err := e.g.Model(&db.OAuthToken{}).Where("rotated_at IS NOT NULL").Update("rotated_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if st, out := refresh(first.Refresh); st != http.StatusBadRequest || out.Error != "invalid_grant" {
		t.Errorf("replay = %d %+v", st, out)
	}
	if st, _ := refresh(second.Refresh); st != http.StatusBadRequest {
		t.Errorf("refresh after replay = %d", st)
	}
	if st := e.mcpStatus(t, second.Access); st != http.StatusUnauthorized {
		t.Errorf("access after replay = %d", st)
	}
}

func TestConfidentialRefreshAndRevoke(t *testing.T) {
	e := mcpSetup(t)
	e.signIn(t)
	creds, tok := e.connect(t, "client_secret_post")
	form := with(creds, "grant_type", "refresh_token", "refresh_token", tok.Refresh)
	if st, out := e.token(t, with(form, "client_secret", "wrong")); st != http.StatusUnauthorized || out.Error != "invalid_client" {
		t.Errorf("wrong secret = %d %+v", st, out)
	}
	if st, out := e.token(t, form); st != http.StatusOK || out.Refresh != tok.Refresh {
		t.Errorf("refresh = %d %+v", st, out)
	}
	if res := e.form(t, "/oauth/revoke", with(creds, "token", tok.Refresh)); res.code != http.StatusOK {
		t.Errorf("revoke = %d", res.code)
	}
	if st := e.mcpStatus(t, tok.Access); st != http.StatusUnauthorized {
		t.Errorf("access after revoke = %d", st)
	}
	if res := e.form(t, "/oauth/revoke", with(creds, "token", "unknown")); res.code != http.StatusOK {
		t.Errorf("revoke unknown = %d", res.code)
	}
}

func TestDisconnectFromDeviceList(t *testing.T) {
	e := mcpSetup(t)
	e.signIn(t)
	_, tok := e.connect(t, "none")
	session, err := auth.Login(t.Context(), e.g, "ada@example.com", pw)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Sessions []auth.SessionInfo `json:"sessions"`
	}
	e.send(t, http.MethodGet, "/v1/account", "", session, "").decode(t, &out)
	id := ""
	for _, s := range out.Sessions {
		if s.UserAgent == "Claude (connected app)" {
			id = s.ID
		}
	}
	if id == "" || len(out.Sessions) != 3 {
		t.Fatalf("sessions = %+v", out.Sessions)
	}
	if _, err := auth.CreateUser(t.Context(), e.g, "bob@example.com", pw); err != nil {
		t.Fatal(err)
	}
	bob, err := auth.Login(t.Context(), e.g, "bob@example.com", pw)
	if err != nil {
		t.Fatal(err)
	}
	e.send(t, http.MethodDelete, "/v1/account/sessions/"+id, "", bob, "")
	if st := e.mcpStatus(t, tok.Access); st != http.StatusOK {
		t.Errorf("someone else disconnected the app: %d", st)
	}
	if res := e.send(t, http.MethodDelete, "/v1/account/sessions/"+id, "", session, ""); res.code != http.StatusNoContent {
		t.Errorf("disconnect = %d", res.code)
	}
	if st := e.mcpStatus(t, tok.Access); st != http.StatusUnauthorized {
		t.Errorf("access after disconnect = %d", st)
	}
}

func TestDeleteAccountRemovesGrants(t *testing.T) {
	e := mcpSetup(t)
	e.signIn(t)
	_, tok := e.connect(t, "none")
	if res := e.form(t, "/account/delete", url.Values{"password": {pw}}); res.code != http.StatusSeeOther {
		t.Fatalf("delete = %d", res.code)
	}
	if st := e.mcpStatus(t, tok.Access); st != http.StatusUnauthorized {
		t.Errorf("access after delete = %d", st)
	}
	for _, m := range []any{&db.OAuthGrant{}, &db.OAuthToken{}} {
		var n int64
		if err := e.g.Model(m).Count(&n).Error; err != nil || n != 0 {
			t.Errorf("%T: %d left, %v", m, n, err)
		}
	}
}

type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

func TestMCPTools(t *testing.T) {
	e := mcpSetup(t)
	e.signIn(t)
	_, tok := e.connect(t, "none")
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(),
		&mcp.StreamableClientTransport{Endpoint: e.url + "/mcp", HTTPClient: &http.Client{Transport: bearer{tok.Access, e.client.Transport}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cs.Close(); err != nil {
			t.Error(err)
		}
	}()

	call := func(name, args string) (string, bool) {
		t.Helper()
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(args)})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var b strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		return b.String(), res.IsError
	}
	must := func(name, args string, wants ...string) string {
		t.Helper()
		out, bad := call(name, args)
		for _, w := range wants {
			if bad || !strings.Contains(out, w) {
				t.Fatalf("%s %s = %q (error %v), want %q", name, args, out, bad, w)
			}
		}
		return out
	}
	lineID := func(out string) string { return out[strings.LastIndex(out, "line_id=")+len("line_id="):] }

	list, err := cs.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 9 {
		t.Fatalf("tools = %+v, %v", list, err)
	}

	engine := lineID(must("add_line", `{"card_id":"today:2026-03-14","text":"Oil the engine"}`, "Added to today:2026-03-14"))
	notes := lineID(must("add_line", `{"card_id":"next","text":"Write notes"}`, `[empty] "Write notes"`))
	must("move_line", `{"line_id":"`+notes+`","card_id":"today:2026-03-14"}`, "Moved to today:2026-03-14")
	must("update_line", `{"line_id":"`+engine+`","signal":"done"}`, `[done] "Oil the engine"`)
	must("update_line", `{"line_id":"`+notes+`","text":"Write better notes"}`, `[empty] "Write better notes"`)
	must("set_card_signal", `{"card_id":"today:2026-03-14","card_signal":2}`, "2 of 3 dots")
	must("get_board", `{"date":"2026-03-15"}`, "today:2026-03-15 (0 of 3 dots)\n(no lines)", "Unfinished on today:2026-03-14", "Write better notes")
	carried := lineID(must("carry_over", `{"from_card_id":"today:2026-03-14","to_date":"2026-03-15","line_ids":["`+notes+`"]}`, "Carried 1"))
	must("get_card", `{"card_id":"today:2026-03-14"}`, `[migrated] "Write better notes"`)
	must("list_archive", `{"before":"2026-03-15"}`, "today:2026-03-14: 1 of 2 done, 2 of 3 dots")
	must("delete_line", `{"line_id":"`+carried+`"}`, "Deleted from today:2026-03-15")

	for name, c := range map[string][3]string{
		"gone":   {"delete_line", `{"line_id":"` + carried + `"}`, "not found"},
		"date":   {"get_board", `{"date":"tomorrow"}`, "YYYY-MM-DD"},
		"blank":  {"update_line", `{"line_id":"` + engine + `","text":" "}`, "text is empty"},
		"signal": {"update_line", `{"line_id":"` + engine + `","signal":"migrated"}`, "signal"},
	} {
		if out, bad := call(c[0], c[1]); !bad || !strings.Contains(out, c[2]) {
			t.Errorf("%s = %q (error %v), want error with %q", name, out, bad, c[2])
		}
	}
	for range 10 {
		must("add_line", `{"card_id":"someday","text":"Fill"}`, "Added")
	}
	if out, bad := call("add_line", `{"card_id":"someday","text":"One more"}`); !bad || !strings.Contains(out, "full") {
		t.Errorf("full card = %q (error %v)", out, bad)
	}
}
