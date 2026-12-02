package cards_test

import (
	"fmt"
	"testing"

	"gorm.io/gorm"

	"go.icco.me/glanced-api/internal/db"
	"go.icco.me/glanced-api/internal/dbtest"
	"go.icco.me/glanced-api/internal/syncer"
)

const (
	ada = "0199a000-0000-7000-8000-00000000000a"
	bob = "0199a000-0000-7000-8000-00000000000b"
)

func newDB(t *testing.T) *gorm.DB {
	t.Helper()
	g := dbtest.New(t)
	for i, id := range []string{ada, bob} {
		if err := g.Create(&db.User{ID: id, Email: fmt.Sprintf("user%d@example.com", i), PasswordHash: "x"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func ptr(s string) *string { return &s }

func mkCard(id string, signal int) db.Card {
	c := db.Card{ID: id, CardSignal: signal, UpdatedAtMs: 100, DeviceID: "phone"}
	switch id {
	case "next", "someday":
		c.Kind = id
	default:
		c.Kind = "today"
		c.Date = ptr(id[len("today:"):])
	}
	return c
}

func mkLine(id, cardID string, pos int, text, signal string) db.Line {
	return db.Line{ID: id, CardID: cardID, Position: pos, Text: text, Signal: signal, UpdatedAtMs: 100, DeviceID: "phone"}
}

func seed(t *testing.T, g *gorm.DB, user string, cards []db.Card, lines []db.Line) {
	t.Helper()
	err := g.Transaction(func(tx *gorm.DB) error {
		for i := range cards {
			cards[i].UserID = user
			if _, err := syncer.SaveCard(tx, &cards[i]); err != nil {
				return err
			}
		}
		for i := range lines {
			lines[i].UserID = user
			if _, err := syncer.SaveLine(tx, &lines[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func positions(lines []db.Line) []int {
	out := make([]int, len(lines))
	for i, l := range lines {
		out[i] = l.Position
	}
	return out
}

func ids(lines []db.Line) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.ID
	}
	return out
}
