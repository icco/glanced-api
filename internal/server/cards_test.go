package server_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.icco.me/glanced-api/internal/auth"
	"go.icco.me/glanced-api/internal/cards"
	"go.icco.me/glanced-api/internal/db"
)

func addLine(t *testing.T, ts *httptest.Server, token, cardID, text string) db.Line {
	t.Helper()
	res := do(t, ts, http.MethodPost, "/v1/cards/"+cardID+"/lines", token, `{"text":"`+text+`"}`)
	if res.code != http.StatusCreated {
		t.Fatalf("add %q = %d %s", text, res.code, res.body)
	}
	var l db.Line
	res.decode(t, &l)
	return l
}

func TestCardRoutesFlow(t *testing.T) {
	ts, tok := setup(t)
	l := addLine(t, ts, tok, "today:2026-12-02", "Ship the PR")
	if res := do(t, ts, http.MethodPatch, "/v1/lines/"+l.ID, tok, `{"signal":"half"}`); res.code != http.StatusOK {
		t.Fatalf("patch = %d %s", res.code, res.body)
	}
	if res := do(t, ts, http.MethodPut, "/v1/cards/today:2026-12-02/signal", tok, `{"card_signal":2}`); res.code != http.StatusOK {
		t.Fatalf("rate = %d %s", res.code, res.body)
	}
	res := do(t, ts, http.MethodGet, "/v1/board?date=2026-12-02", tok, "")
	if res.code != http.StatusOK {
		t.Fatalf("board = %d %s", res.code, res.body)
	}
	var b cards.Board
	res.decode(t, &b)
	if len(b.Today.Lines) != 1 || b.Today.Lines[0].Signal != "half" || b.Today.Card.CardSignal != 2 {
		t.Errorf("board today = %+v", b.Today)
	}
	res = do(t, ts, http.MethodGet, "/v1/cards/today%3A2026-12-02", tok, "")
	var c cards.CardLines
	if res.code != http.StatusOK {
		t.Fatalf("escaped card id = %d %s", res.code, res.body)
	}
	res.decode(t, &c)
	if c.Card.ID != "today:2026-12-02" || len(c.Lines) != 1 {
		t.Errorf("escaped card id = %+v", c)
	}
	res = do(t, ts, http.MethodGet, "/v1/sync/pull?cursor=0", tok, "")
	var p struct {
		Cards []db.Card `json:"cards"`
		Lines []db.Line `json:"lines"`
	}
	res.decode(t, &p)
	if len(p.Cards) != 1 || p.Cards[0].DeviceID != "web" || len(p.Lines) != 1 || p.Lines[0].DeviceID != "web" {
		t.Errorf("pull = %s", res.body)
	}
}

func TestCardRoutesMoveAndDelete(t *testing.T) {
	ts, tok := setup(t)
	l := addLine(t, ts, tok, "next", "Taxes")
	res := do(t, ts, http.MethodPost, "/v1/lines/"+l.ID+"/move", tok, `{"card_id":"someday"}`)
	if res.code != http.StatusOK {
		t.Fatalf("move = %d %s", res.code, res.body)
	}
	var moved db.Line
	res.decode(t, &moved)
	if moved.CardID != "someday" {
		t.Errorf("moved = %+v", moved)
	}
	if res := do(t, ts, http.MethodDelete, "/v1/lines/"+l.ID, tok, ""); res.code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", res.code, res.body)
	}
	var c cards.CardLines
	do(t, ts, http.MethodGet, "/v1/cards/someday", tok, "").decode(t, &c)
	if len(c.Lines) != 0 {
		t.Errorf("someday lines = %+v", c.Lines)
	}
}

func TestCardRoutesFull(t *testing.T) {
	ts, tok := setup(t)
	for i := range cards.LinesPerCard {
		addLine(t, ts, tok, "next", fmt.Sprintf("task %d", i))
	}
	res := do(t, ts, http.MethodPost, "/v1/cards/next/lines", tok, `{"text":"one more"}`)
	if res.code != http.StatusConflict || string(res.compact()) != `{"error":"cardisfull"}` {
		t.Errorf("eleventh = %d %s", res.code, res.body)
	}
}

func TestCardRoutesCarryOver(t *testing.T) {
	ts, tok := setup(t)
	a := addLine(t, ts, tok, "today:2026-12-01", "Ship the PR")
	b := addLine(t, ts, tok, "today:2026-12-01", "Review design doc")
	body := fmt.Sprintf(`{"from_card_id":"today:2026-12-01","to_date":"2026-12-02","line_ids":[%q,%q]}`, a.ID, b.ID)
	res := do(t, ts, http.MethodPost, "/v1/carry-over", tok, body)
	if res.code != http.StatusOK {
		t.Fatalf("carry = %d %s", res.code, res.body)
	}
	var out struct {
		Lines []db.Line `json:"lines"`
	}
	res.decode(t, &out)
	if len(out.Lines) != 2 || out.Lines[0].CardID != "today:2026-12-02" || out.Lines[1].Text != "Review design doc" {
		t.Errorf("copies = %+v", out.Lines)
	}
}

func TestCardRoutesArchive(t *testing.T) {
	ts, tok := setup(t)
	addLine(t, ts, tok, "today:2026-11-30", "Book flights")
	addLine(t, ts, tok, "today:2026-12-01", "Ship the PR")
	res := do(t, ts, http.MethodGet, "/v1/archive?before=2026-12-02&limit=1", tok, "")
	if res.code != http.StatusOK {
		t.Fatalf("archive = %d %s", res.code, res.body)
	}
	var out struct {
		Cards []cards.ArchiveRow `json:"cards"`
		More  bool               `json:"more"`
	}
	res.decode(t, &out)
	if len(out.Cards) != 1 || out.Cards[0].Card.ID != "today:2026-12-01" || out.Cards[0].Total != 1 || !out.More {
		t.Errorf("archive = %s", res.body)
	}
}

func TestCardRoutesBadInput(t *testing.T) {
	ts, tok := setup(t)
	l := addLine(t, ts, tok, "next", "Taxes")
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/board?date=2026-02-30", ""},
		{http.MethodGet, "/v1/board", ""},
		{http.MethodGet, "/v1/cards/later", ""},
		{http.MethodGet, "/v1/archive?before=2026-12-02&limit=x", ""},
		{http.MethodGet, "/v1/archive?before=2026-12-02&limit=-1", ""},
		{http.MethodPatch, "/v1/lines/" + l.ID, `{"signal":"migrated"}`},
		{http.MethodPost, "/v1/cards/next/lines", `{`},
		{http.MethodPut, "/v1/cards/next/signal", `{}`},
		{http.MethodPost, "/v1/carry-over", `{"from_card_id":"next","to_date":"2026-12-02","line_ids":[]}`},
	} {
		res := do(t, ts, tc.method, tc.path, tok, tc.body)
		var e struct{ Error string }
		res.decode(t, &e)
		if res.code != http.StatusBadRequest || e.Error == "" {
			t.Errorf("%s %s %s = %d %s", tc.method, tc.path, tc.body, res.code, res.body)
		}
	}
}

func TestCardRoutesOtherUser(t *testing.T) {
	ts, tok, g := setupDB(t)
	if _, err := auth.CreateUser(context.Background(), g, "bob@example.com", pw); err != nil {
		t.Fatal(err)
	}
	bob := login(t, ts, "bob@example.com")
	l := addLine(t, ts, tok, "next", "Taxes")
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPatch, "/v1/lines/" + l.ID, `{"text":"Bob was here"}`},
		{http.MethodPost, "/v1/lines/" + l.ID + "/move", `{"card_id":"someday"}`},
		{http.MethodDelete, "/v1/lines/" + l.ID, ""},
	} {
		if res := do(t, ts, tc.method, tc.path, bob, tc.body); res.code != http.StatusNotFound {
			t.Errorf("bob %s %s = %d %s", tc.method, tc.path, res.code, res.body)
		}
	}
	var c cards.CardLines
	do(t, ts, http.MethodGet, "/v1/cards/next", tok, "").decode(t, &c)
	if len(c.Lines) != 1 || c.Lines[0].Text != "Taxes" || c.Lines[0].UpdatedAtMs != l.UpdatedAtMs {
		t.Errorf("ada's line = %+v", c.Lines)
	}
}

func TestCardRoutesNeedAuth(t *testing.T) {
	ts, _ := setup(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/v1/board?date=2026-12-02"},
		{http.MethodGet, "/v1/archive?before=2026-12-02"},
		{http.MethodGet, "/v1/cards/next"},
		{http.MethodPost, "/v1/cards/next/lines"},
		{http.MethodPatch, "/v1/lines/x"},
		{http.MethodPost, "/v1/lines/x/move"},
		{http.MethodDelete, "/v1/lines/x"},
		{http.MethodPut, "/v1/cards/next/signal"},
		{http.MethodPost, "/v1/carry-over"},
	} {
		if res := do(t, ts, tc.method, tc.path, "", "{}"); res.code != http.StatusUnauthorized {
			t.Errorf("%s %s = %d", tc.method, tc.path, res.code)
		}
	}
}

func TestCardRoutesPercentInLineID(t *testing.T) {
	ts, tok := setup(t)
	push := `{"device_id":"dev-a","cards":[{"id":"next","kind":"next","date":null,"card_signal":0,"updated_at":100,"device_id":"dev-a","deleted":false}],"lines":[{"id":"task%20one","card_id":"next","position":0,"text":"Email Ada","signal":"empty","migrated_to":null,"updated_at":100,"device_id":"dev-a","deleted":false}]}`
	if res := do(t, ts, http.MethodPost, "/v1/sync/push", tok, push); res.code != http.StatusOK {
		t.Fatalf("push = %d %s", res.code, res.body)
	}
	if res := do(t, ts, http.MethodPatch, "/v1/lines/task%2520one", tok, `{"signal":"half"}`); res.code != http.StatusOK {
		t.Fatalf("patch = %d %s", res.code, res.body)
	}
	res := do(t, ts, http.MethodGet, "/v1/cards/next", tok, "")
	var c cards.CardLines
	res.decode(t, &c)
	if len(c.Lines) != 1 || c.Lines[0].ID != "task%20one" || c.Lines[0].Signal != "half" {
		t.Errorf("next = %+v", c.Lines)
	}
}
