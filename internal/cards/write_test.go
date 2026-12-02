package cards_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"go.icco.me/glanced-api/internal/cards"
	"go.icco.me/glanced-api/internal/db"
	"go.icco.me/glanced-api/internal/syncer"
)

var now = time.UnixMilli(1_000_000)

func intp(n int) *int { return &n }

func isInvalid(err error) bool {
	var inv *cards.InvalidError
	return errors.As(err, &inv)
}

func fullCard(id string) []db.Line {
	lines := make([]db.Line, cards.LinesPerCard)
	for i := range lines {
		lines[i] = mkLine(fmt.Sprintf("full%d", i), id, i, fmt.Sprintf("task %d", i), "empty")
	}
	return lines
}

func pulled(t *testing.T, g *gorm.DB, user string) syncer.Page {
	t.Helper()
	p, err := syncer.Pull(ctx, g, user, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAddLineFirstFreeSlot(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("next", 0)}, []db.Line{
		mkLine("a", "next", 0, "zero", "empty"),
		mkLine("b", "next", 1, "one", "empty"),
	})
	l, err := cards.AddLine(ctx, g, ada, "next", "Taxes", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if l.Position != 2 || l.DeviceID != "web" || l.Signal != "empty" || l.UpdatedAtMs != 1_000_000 || l.Text != "Taxes" || l.MigratedTo != nil {
		t.Errorf("line = %+v", l)
	}
}

func TestAddLineRequestedSlot(t *testing.T) {
	g := newDB(t)
	l, err := cards.AddLine(ctx, g, ada, "next", "Taxes", intp(5), now)
	if err != nil || l.Position != 5 {
		t.Fatalf("line = %+v, %v", l, err)
	}
	seed(t, g, ada, nil, []db.Line{mkLine("z", "next", 0, "zero", "empty")})
	l, err = cards.AddLine(ctx, g, ada, "next", "Dentist", intp(0), now)
	if err != nil || l.Position != 1 {
		t.Errorf("taken slot: line = %+v, %v", l, err)
	}
}

func TestAddLineFull(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("next", 0)}, fullCard("next"))
	if _, err := cards.AddLine(ctx, g, ada, "next", "one more", nil, now); !errors.Is(err, cards.ErrCardFull) {
		t.Fatalf("err = %v, want ErrCardFull", err)
	}
	got, err := cards.GetCard(ctx, g, ada, "next")
	if err != nil || len(got.Lines) != cards.LinesPerCard {
		t.Errorf("lines = %d, %v", len(got.Lines), err)
	}
}

func TestAddLineCreatesCard(t *testing.T) {
	g := newDB(t)
	if _, err := cards.AddLine(ctx, g, ada, "today:2026-12-02", "Ship the PR", nil, now); err != nil {
		t.Fatal(err)
	}
	p := pulled(t, g, ada)
	if len(p.Cards) != 1 || p.Cards[0].ID != "today:2026-12-02" || p.Cards[0].CardSignal != 0 || p.Cards[0].DeviceID != "web" {
		t.Errorf("cards = %+v", p.Cards)
	}
	if len(p.Lines) != 1 {
		t.Errorf("lines = %+v", p.Lines)
	}
}

func TestAddLineRevivesDeletedCard(t *testing.T) {
	g := newDB(t)
	c := mkCard("today:2026-12-02", 2)
	c.Deleted = true
	c.UpdatedAtMs = 5_000_000
	seed(t, g, ada, []db.Card{c}, nil)
	if _, err := cards.AddLine(ctx, g, ada, "today:2026-12-02", "Ship the PR", nil, now); err != nil {
		t.Fatal(err)
	}
	got, err := cards.GetCard(ctx, g, ada, "today:2026-12-02")
	if err != nil {
		t.Fatal(err)
	}
	if got.Card.Deleted || got.Card.UpdatedAtMs != 5_000_001 || got.Card.CardSignal != 0 || len(got.Lines) != 1 {
		t.Errorf("card = %+v, lines = %d", got.Card, len(got.Lines))
	}
}

func TestAddLineEmptyText(t *testing.T) {
	g := newDB(t)
	if _, err := cards.AddLine(ctx, g, ada, "next", "   ", nil, now); !isInvalid(err) {
		t.Errorf("err = %v, want InvalidError", err)
	}
}

func TestAddLineConcurrentLastSlot(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("next", 0)}, fullCard("next")[:9])
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = cards.AddLine(ctx, g, ada, "next", fmt.Sprintf("racer %d", i), nil, now)
		})
	}
	wg.Wait()
	ok, full := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, cards.ErrCardFull):
			full++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if ok != 1 || full != 1 {
		t.Errorf("ok = %d, full = %d", ok, full)
	}
	got, err := cards.GetCard(ctx, g, ada, "next")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for _, l := range got.Lines {
		if seen[l.Position] {
			t.Errorf("two live lines at %d", l.Position)
		}
		seen[l.Position] = true
	}
}

func TestUpdateLine(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("next", 0)}, []db.Line{mkLine("a", "next", 0, "Taxes", "empty")})
	l, err := cards.UpdateLine(ctx, g, ada, "a", ptr("Do taxes"), nil, now)
	if err != nil || l.Text != "Do taxes" || l.Signal != "empty" || l.DeviceID != "web" {
		t.Fatalf("text change = %+v, %v", l, err)
	}
	l, err = cards.UpdateLine(ctx, g, ada, "a", nil, ptr("half"), now)
	if err != nil || l.Signal != "half" || l.Text != "Do taxes" {
		t.Fatalf("signal change = %+v, %v", l, err)
	}
	if _, err := cards.UpdateLine(ctx, g, ada, "a", nil, ptr("migrated"), now); !isInvalid(err) {
		t.Errorf("migrated: err = %v", err)
	}
	if _, err := cards.UpdateLine(ctx, g, ada, "a", ptr("  "), nil, now); !isInvalid(err) {
		t.Errorf("blank text: err = %v", err)
	}
	if _, err := cards.UpdateLine(ctx, g, ada, "a", nil, nil, now); !isInvalid(err) {
		t.Errorf("no change: err = %v", err)
	}
}

func TestUpdateLineAfterFutureClock(t *testing.T) {
	g := newDB(t)
	future := mkLine("a", "next", 0, "Taxes", "empty")
	future.UpdatedAtMs = 9_000_000
	seed(t, g, ada, []db.Card{mkCard("next", 0)}, []db.Line{future})
	l, err := cards.UpdateLine(ctx, g, ada, "a", ptr("Do taxes"), nil, now)
	if err != nil || l.UpdatedAtMs != 9_000_001 {
		t.Fatalf("line = %+v, %v", l, err)
	}
	p := pulled(t, g, ada)
	if len(p.Lines) != 1 || p.Lines[0].Text != "Do taxes" {
		t.Errorf("pulled = %+v", p.Lines)
	}
}

func TestUpdateLineNotFound(t *testing.T) {
	g := newDB(t)
	gone := mkLine("gone", "next", 1, "Gone", "empty")
	gone.Deleted = true
	seed(t, g, ada, []db.Card{mkCard("next", 0)}, []db.Line{gone})
	seed(t, g, bob, []db.Card{mkCard("next", 0)}, []db.Line{mkLine("bobs", "next", 0, "Bob's", "empty")})
	for _, id := range []string{"gone", "missing", "bobs"} {
		if _, err := cards.UpdateLine(ctx, g, ada, id, ptr("x"), nil, now); !errors.Is(err, cards.ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", id, err)
		}
	}
}

func TestDeleteLine(t *testing.T) {
	g := newDB(t)
	seed(t, g, ada, []db.Card{mkCard("next", 0)}, []db.Line{mkLine("a", "next", 0, "Taxes", "empty")})
	l, err := cards.DeleteLine(ctx, g, ada, "a", now)
	if err != nil || !l.Deleted {
		t.Fatalf("line = %+v, %v", l, err)
	}
	got, err := cards.GetCard(ctx, g, ada, "next")
	if err != nil || len(got.Lines) != 0 {
		t.Errorf("lines = %+v, %v", got.Lines, err)
	}
	p := pulled(t, g, ada)
	if len(p.Lines) != 1 || !p.Lines[0].Deleted {
		t.Errorf("pulled = %+v", p.Lines)
	}
}

func TestSetCardSignal(t *testing.T) {
	g := newDB(t)
	c, err := cards.SetCardSignal(ctx, g, ada, "today:2026-12-02", 2, now)
	if err != nil || c.CardSignal != 2 || c.Kind != "today" {
		t.Fatalf("card = %+v, %v", c, err)
	}
	got, err := cards.GetCard(ctx, g, ada, "today:2026-12-02")
	if err != nil || got.Card.CardSignal != 2 {
		t.Errorf("stored = %+v, %v", got.Card, err)
	}
	for _, n := range []int{4, -1} {
		if _, err := cards.SetCardSignal(ctx, g, ada, "today:2026-12-02", n, now); !isInvalid(err) {
			t.Errorf("%d: err = %v", n, err)
		}
	}
}
