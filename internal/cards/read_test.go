package cards_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"go.icco.me/glanced-api/internal/cards"
	"go.icco.me/glanced-api/internal/db"
)

var ctx = context.Background()

func TestParseCardID(t *testing.T) {
	for _, id := range []string{"next", "someday"} {
		kind, date, err := cards.ParseCardID(id)
		if err != nil || kind != id || date != nil {
			t.Errorf("ParseCardID(%q) = %q, %v, %v", id, kind, date, err)
		}
	}
	kind, date, err := cards.ParseCardID("today:2026-12-02")
	if err != nil || kind != "today" || date == nil || *date != "2026-12-02" {
		t.Errorf("today = %q, %v, %v", kind, date, err)
	}
	for _, id := range []string{"today:2026-02-30", "today:", "today:2026-12-2", "later", ""} {
		var inv *cards.InvalidError
		if _, _, err := cards.ParseCardID(id); !errors.As(err, &inv) {
			t.Errorf("ParseCardID(%q) err = %v, want InvalidError", id, err)
		}
	}
}

func TestGetCardOrdersLines(t *testing.T) {
	g := newDB(t)
	newer := mkLine("e", "next", 5, "newer", "empty")
	newer.UpdatedAtMs = 200
	deleted := mkLine("d", "next", 1, "gone", "empty")
	deleted.Deleted = true
	seed(t, g, ada, []db.Card{mkCard("next", 0)}, []db.Line{
		mkLine("a", "next", 3, "three", "empty"),
		mkLine("b", "next", 0, "zero", "empty"),
		mkLine("c", "next", 12, "overflow", "empty"),
		deleted,
		newer,
		mkLine("f", "next", 5, "older", "empty"),
	})
	got, err := cards.GetCard(ctx, g, ada, "next")
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{0, 3, 5, 5, 12}; !slices.Equal(positions(got.Lines), want) {
		t.Errorf("positions = %v, want %v", positions(got.Lines), want)
	}
	if got.Lines[2].ID != "f" {
		t.Errorf("first at 5 = %q, want the older line f", got.Lines[2].ID)
	}
}

func TestGetCardMissing(t *testing.T) {
	g := newDB(t)
	got, err := cards.GetCard(ctx, g, ada, "today:2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	c := got.Card
	if c.ID != "today:2026-12-02" || c.Kind != "today" || c.Date == nil || *c.Date != "2026-12-02" || c.CardSignal != 0 {
		t.Errorf("card = %+v", c)
	}
	if got.Lines == nil || len(got.Lines) != 0 {
		t.Errorf("lines = %#v, want empty non-nil", got.Lines)
	}
	var n int64
	if err := g.Model(&db.Card{}).Count(&n).Error; err != nil || n != 0 {
		t.Errorf("cards stored = %d, %v", n, err)
	}
}

func TestBoardCarryOffer(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("today:2026-11-30", 0)}, []db.Line{
		mkLine("a", "today:2026-11-30", 1, "Review design doc", "half"),
		mkLine("b", "today:2026-11-30", 0, "Ship the PR", "empty"),
		mkLine("c", "today:2026-11-30", 2, "Email Ada", "done"),
		mkLine("d", "today:2026-11-30", 3, "Book flights", "delegated"),
	})
	b, err := cards.GetBoard(ctx, g, ada, "2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	if b.CarryOver == nil || b.CarryOver.From.ID != "today:2026-11-30" {
		t.Fatalf("offer = %+v", b.CarryOver)
	}
	if got := ids(b.CarryOver.Lines); !slices.Equal(got, []string{"b", "a"}) {
		t.Errorf("offered = %v, want [b a]", got)
	}
	if b.Today.Card.ID != "today:2026-12-02" || b.Next.Card.ID != "next" || b.Someday.Card.ID != "someday" {
		t.Errorf("board cards = %s %s %s", b.Today.Card.ID, b.Next.Card.ID, b.Someday.Card.ID)
	}
}

func TestBoardOfferComesFromMostRecentCard(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("today:2026-11-30", 0), mkCard("today:2026-12-01", 0)}, []db.Line{
		mkLine("a", "today:2026-11-30", 0, "Ship the PR", "empty"),
	})
	b, err := cards.GetBoard(ctx, g, ada, "2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	if b.CarryOver != nil {
		t.Errorf("offer = %+v, want nil because 2026-12-01 has nothing open", b.CarryOver)
	}
}

func TestBoardNoOfferWhenTodayHasLines(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("today:2026-11-30", 0), mkCard("today:2026-12-02", 0)}, []db.Line{
		mkLine("a", "today:2026-11-30", 0, "Ship the PR", "empty"),
		mkLine("b", "today:2026-12-02", 0, "Email Ada", "empty"),
	})
	b, err := cards.GetBoard(ctx, g, ada, "2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	if b.CarryOver != nil {
		t.Errorf("offer = %+v, want nil", b.CarryOver)
	}
}

func TestBoardNoOfferWhenNothingOpen(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("today:2026-11-30", 0)}, []db.Line{
		mkLine("a", "today:2026-11-30", 0, "Ship the PR", "done"),
		mkLine("b", "today:2026-11-30", 1, "Email Ada", "migrated"),
	})
	b, err := cards.GetBoard(ctx, g, ada, "2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	if b.CarryOver != nil {
		t.Errorf("offer = %+v, want nil", b.CarryOver)
	}
}

func TestBoardDeletedTodayCard(t *testing.T) {
	g := newDB(t)
	c := mkCard("today:2026-12-02", 2)
	c.Deleted = true
	seed(t, g, ada, []db.Card{c}, nil)
	b, err := cards.GetBoard(ctx, g, ada, "2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	if b.Today.Card.CardSignal != 0 || b.Today.Card.Deleted {
		t.Errorf("today = %+v, want a zero card", b.Today.Card)
	}
}

func TestBoardBadDate(t *testing.T) {
	g := newDB(t)
	var inv *cards.InvalidError
	if _, err := cards.GetBoard(ctx, g, ada, "2026-02-30"); !errors.As(err, &inv) {
		t.Errorf("err = %v, want InvalidError", err)
	}
}

func TestArchive(t *testing.T) {
	g := newDB(t)
	gone := mkCard("today:2026-11-27", 0)
	gone.Deleted = true
	deletedLine := mkLine("c", "today:2026-11-30", 2, "Old", "done")
	deletedLine.Deleted = true
	seed(t, g, ada, []db.Card{
		gone, mkCard("today:2026-11-28", 0), mkCard("today:2026-11-29", 1), mkCard("today:2026-11-30", 3), mkCard("today:2026-12-02", 0), mkCard("next", 0),
	}, []db.Line{
		mkLine("a", "today:2026-11-30", 0, "Ship the PR", "empty"),
		mkLine("b", "today:2026-11-30", 1, "Email Ada", "done"),
		deletedLine,
	})
	rows, more, err := cards.Archive(ctx, g, ada, "2026-12-02", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || !more {
		t.Fatalf("rows = %d, more = %v", len(rows), more)
	}
	if rows[0].Card.ID != "today:2026-11-30" || rows[1].Card.ID != "today:2026-11-29" {
		t.Errorf("order = %s, %s", rows[0].Card.ID, rows[1].Card.ID)
	}
	if rows[0].Done != 1 || rows[0].Total != 2 || rows[0].Card.CardSignal != 3 {
		t.Errorf("row = %+v", rows[0])
	}
	rows, more, err = cards.Archive(ctx, g, ada, "2026-11-29", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || more || rows[0].Card.ID != "today:2026-11-28" {
		t.Errorf("second page = %+v, more = %v", rows, more)
	}
}

func TestGetCardIsolatedByUser(t *testing.T) {
	g := newDB(t)
	seed(t, g, bob, []db.Card{mkCard("next", 2)}, []db.Line{mkLine("a", "next", 0, "Bob's line", "empty")})
	got, err := cards.GetCard(ctx, g, ada, "next")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Lines) != 0 || got.Card.CardSignal != 0 {
		t.Errorf("ada sees %+v", got)
	}
}
