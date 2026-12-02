package cards_test

import (
	"errors"
	"testing"

	"gorm.io/gorm"

	"go.icco.me/glanced-api/internal/cards"
	"go.icco.me/glanced-api/internal/db"
)

func TestMoveLine(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("next", 0), mkCard("someday", 0)}, []db.Line{
		mkLine("a", "next", 4, "Taxes", "half"),
		mkLine("s", "someday", 0, "Learn Welsh", "empty"),
	})
	l, err := cards.MoveLine(ctx, g, ada, "a", "someday", now)
	if err != nil {
		t.Fatal(err)
	}
	if l.CardID != "someday" || l.Position != 1 || l.Signal != "half" || l.DeviceID != "web" {
		t.Errorf("line = %+v", l)
	}
	got, err := cards.GetCard(ctx, g, ada, "next")
	if err != nil || len(got.Lines) != 0 {
		t.Errorf("next lines = %+v, %v", got.Lines, err)
	}
}

func TestMoveLineToTodayFromArchive(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("today:2026-11-30", 0)}, []db.Line{mkLine("a", "today:2026-11-30", 3, "Taxes", "empty")})
	l, err := cards.MoveLine(ctx, g, ada, "a", "today:2026-12-02", now)
	if err != nil || l.CardID != "today:2026-12-02" || l.Position != 0 {
		t.Fatalf("line = %+v, %v", l, err)
	}
	found := false
	for _, c := range pulled(t, g).Cards {
		found = found || (c.ID == "today:2026-12-02" && !c.Deleted)
	}
	if !found {
		t.Error("target card was not created")
	}
}

func TestMoveLineFull(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("next", 0), mkCard("someday", 0)}, append(fullCard("someday"), mkLine("a", "next", 4, "Taxes", "empty")))
	if _, err := cards.MoveLine(ctx, g, ada, "a", "someday", now); !errors.Is(err, cards.ErrCardFull) {
		t.Fatalf("err = %v, want ErrCardFull", err)
	}
	got, err := cards.GetCard(ctx, g, ada, "next")
	if err != nil || len(got.Lines) != 1 || got.Lines[0].Position != 4 || got.Lines[0].UpdatedAtMs != 100 {
		t.Errorf("next lines = %+v, %v", got.Lines, err)
	}
}

func TestMoveLineSameCard(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("next", 0)}, []db.Line{mkLine("a", "next", 4, "Taxes", "empty")})
	if _, err := cards.MoveLine(ctx, g, ada, "a", "next", now); !isInvalid(err) {
		t.Errorf("same card: err = %v", err)
	}
	if _, err := cards.MoveLine(ctx, g, ada, "a", "later", now); !isInvalid(err) {
		t.Errorf("bad card: err = %v", err)
	}
	if _, err := cards.MoveLine(ctx, g, ada, "missing", "someday", now); !errors.Is(err, cards.ErrNotFound) {
		t.Errorf("missing line: err = %v", err)
	}
}

func seedYesterday(t *testing.T) *gorm.DB {
	t.Helper()
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("today:2026-12-01", 0), mkCard("next", 0)}, []db.Line{
		mkLine("a", "today:2026-12-01", 0, "Ship the PR", "empty"),
		mkLine("b", "today:2026-12-01", 1, "Review design doc", "half"),
		mkLine("c", "today:2026-12-01", 2, "Book flights", "done"),
		mkLine("n", "next", 0, "Taxes", "empty"),
	})
	return g
}

func TestCarryOver(t *testing.T) {
	g := seedYesterday(t)
	copies, err := cards.CarryOver(ctx, g, ada, "today:2026-12-01", "2026-12-02", []string{"a", "b", "c"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(copies) != 2 {
		t.Fatalf("copies = %+v", copies)
	}
	for i, want := range []string{"Ship the PR", "Review design doc"} {
		c := copies[i]
		if c.CardID != "today:2026-12-02" || c.Position != i || c.Signal != "empty" || c.Text != want {
			t.Errorf("copy %d = %+v", i, c)
		}
	}
	got, err := cards.GetCard(ctx, g, ada, "today:2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range got.Lines[:2] {
		if l.Signal != "migrated" || l.MigratedTo == nil || *l.MigratedTo != copies[i].ID {
			t.Errorf("original %s = %+v", l.ID, l)
		}
	}
	if done := got.Lines[2]; done.Signal != "done" || done.MigratedTo != nil || done.UpdatedAtMs != 100 {
		t.Errorf("done line = %+v", done)
	}
}

func TestCarryOverTwice(t *testing.T) {
	g := seedYesterday(t)
	ids := []string{"a", "b", "c"}
	if _, err := cards.CarryOver(ctx, g, ada, "today:2026-12-01", "2026-12-02", ids, now); err != nil {
		t.Fatal(err)
	}
	copies, err := cards.CarryOver(ctx, g, ada, "today:2026-12-01", "2026-12-02", ids, now)
	if err != nil || len(copies) != 0 {
		t.Fatalf("second carry = %+v, %v", copies, err)
	}
	got, err := cards.GetCard(ctx, g, ada, "today:2026-12-02")
	if err != nil || len(got.Lines) != 2 {
		t.Errorf("today lines = %d, %v", len(got.Lines), err)
	}
}

func TestCarryOverFullTarget(t *testing.T) {
	g := seedYesterday(t)
	seed(t, g, ada, []db.Card{mkCard("today:2026-12-02", 0)}, fullCard("today:2026-12-02")[:9])
	if _, err := cards.CarryOver(ctx, g, ada, "today:2026-12-01", "2026-12-02", []string{"a", "b"}, now); !errors.Is(err, cards.ErrCardFull) {
		t.Fatalf("err = %v, want ErrCardFull", err)
	}
	from, err := cards.GetCard(ctx, g, ada, "today:2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range from.Lines {
		if l.UpdatedAtMs != 100 || l.MigratedTo != nil {
			t.Errorf("original changed: %+v", l)
		}
	}
	to, err := cards.GetCard(ctx, g, ada, "today:2026-12-02")
	if err != nil || len(to.Lines) != 9 {
		t.Errorf("target lines = %d, %v", len(to.Lines), err)
	}
}

func TestCarryOverBadInput(t *testing.T) {
	g := seedYesterday(t)
	cases := []struct {
		name, from, to string
		ids            []string
	}{
		{"from next", "next", "2026-12-02", []string{"n"}},
		{"same day", "today:2026-12-01", "2026-12-01", []string{"a"}},
		{"earlier day", "today:2026-12-01", "2026-11-30", []string{"a"}},
		{"bad date", "today:2026-12-01", "tomorrow", []string{"a"}},
		{"line on another card", "today:2026-12-01", "2026-12-02", []string{"a", "n"}},
		{"unknown line", "today:2026-12-01", "2026-12-02", []string{"zzz"}},
	}
	for _, tc := range cases {
		if _, err := cards.CarryOver(ctx, g, ada, tc.from, tc.to, tc.ids, now); !isInvalid(err) {
			t.Errorf("%s: err = %v, want InvalidError", tc.name, err)
		}
	}
	got, err := cards.GetCard(ctx, g, ada, "today:2026-12-01")
	if err != nil || got.Lines[0].Signal != "empty" {
		t.Errorf("line a changed after a rejected carry: %+v, %v", got.Lines, err)
	}
}
