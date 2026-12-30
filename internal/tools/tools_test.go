package tools_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"go.icco.me/glanced-api/internal/auth"
	"go.icco.me/glanced-api/internal/dbtest"
	"go.icco.me/glanced-api/internal/tools"
)

type bearer struct {
	token string
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// connect returns an MCP client signed in as a new user.
func connect(t *testing.T) *mcp.ClientSession {
	t.Helper()
	g := dbtest.New(t)
	u, err := auth.CreateUser(t.Context(), g, "ada@example.com", "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "glanced", Version: "test"}, nil)
	tools.Register(srv, g)
	verify := func(context.Context, string, *http.Request) (*sdkauth.TokenInfo, error) {
		return &sdkauth.TokenInfo{UserID: u.ID, Expiration: time.Now().Add(time.Hour)}, nil
	}
	ts := httptest.NewServer(sdkauth.RequireBearerToken(verify, nil)(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true})))
	t.Cleanup(ts.Close)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(),
		&mcp.StreamableClientTransport{Endpoint: ts.URL, HTTPClient: &http.Client{Transport: bearer{"good"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestTools(t *testing.T) {
	cs := connect(t)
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
	readOnly := map[string]bool{"get_board": true, "get_card": true, "list_archive": true}
	for _, tool := range list.Tools {
		a := tool.Annotations
		additive := a.DestructiveHint != nil && !*a.DestructiveHint
		if a.ReadOnlyHint != readOnly[tool.Name] || additive != (tool.Name == "add_line") {
			t.Errorf("%s hints = %+v", tool.Name, a)
		}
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
