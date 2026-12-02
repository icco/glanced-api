package cards

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"go.icco.me/glanced-api/internal/db"
	"go.icco.me/glanced-api/internal/syncer"
)

var settable = map[string]bool{"empty": true, "half": true, "done": true, "delegated": true}

func stamp(now time.Time, prev int64) int64 {
	return max(now.UnixMilli(), prev+1)
}

// withUser runs fn in a transaction holding the user's row lock, so two card
// actions for one user never pick the same slot.
func withUser(ctx context.Context, g *gorm.DB, userID string, fn func(tx *gorm.DB) error) error {
	return g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var u db.User
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id = ?", userID).Take(&u).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return syncer.ErrUnknownUser
		}
		if err != nil {
			return fmt.Errorf("lock user: %w", err)
		}
		return fn(tx)
	})
}

func putCard(tx *gorm.DB, c *db.Card) error {
	ok, err := syncer.SaveCard(tx, c)
	if err != nil {
		return fmt.Errorf("store card %q: %w", c.ID, err)
	}
	if !ok {
		return fmt.Errorf("store card %q: a newer copy exists", c.ID)
	}
	return nil
}

func putLine(tx *gorm.DB, l *db.Line) error {
	ok, err := syncer.SaveLine(tx, l)
	if err != nil {
		return fmt.Errorf("store line %q: %w", l.ID, err)
	}
	if !ok {
		return fmt.Errorf("store line %q: a newer copy exists", l.ID)
	}
	return nil
}

// ensureCard returns the live card with cardID, storing a new one over any
// tombstone when needed.
func ensureCard(tx *gorm.DB, userID, cardID string, now time.Time) (db.Card, error) {
	kind, date, err := ParseCardID(cardID)
	if err != nil {
		return db.Card{}, err
	}
	c, ok, err := storedCard(tx, userID, cardID)
	if err != nil {
		return db.Card{}, err
	}
	if ok && !c.Deleted {
		return c, nil
	}
	c = db.Card{UserID: userID, ID: cardID, Kind: kind, Date: date, UpdatedAtMs: stamp(now, c.UpdatedAtMs), DeviceID: DeviceID}
	if err := putCard(tx, &c); err != nil {
		return db.Card{}, err
	}
	return c, nil
}

// freeSlot returns the lowest position from 0 to 9 with no live line.
func freeSlot(tx *gorm.DB, userID, cardID string) (int, error) {
	var used []int
	err := tx.Model(&db.Line{}).Where("user_id = ? AND card_id = ? AND deleted = false", userID, cardID).Pluck("position", &used).Error
	if err != nil {
		return 0, fmt.Errorf("load positions of %q: %w", cardID, err)
	}
	taken := map[int]bool{}
	for _, p := range used {
		taken[p] = true
	}
	for p := range LinesPerCard {
		if !taken[p] {
			return p, nil
		}
	}
	return 0, ErrCardFull
}

func slotFree(tx *gorm.DB, userID, cardID string, p int) (bool, error) {
	var n int64
	err := tx.Model(&db.Line{}).Where("user_id = ? AND card_id = ? AND deleted = false AND position = ?", userID, cardID, p).Count(&n).Error
	if err != nil {
		return false, fmt.Errorf("check slot %d of %q: %w", p, cardID, err)
	}
	return n == 0, nil
}

// liveLine returns the caller's live line with lineID, or ErrNotFound.
func liveLine(tx *gorm.DB, userID, lineID string) (db.Line, error) {
	var l db.Line
	err := tx.Where("user_id = ? AND id = ? AND deleted = false", userID, lineID).Take(&l).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return l, ErrNotFound
	}
	if err != nil {
		return l, fmt.Errorf("load line %q: %w", lineID, err)
	}
	return l, nil
}

// touch applies change to l, stamps it as a web write, and stores it.
func touch(tx *gorm.DB, l db.Line, now time.Time, change func(*db.Line)) (db.Line, error) {
	change(&l)
	l.UpdatedAtMs = stamp(now, l.UpdatedAtMs)
	l.DeviceID = DeviceID
	if err := putLine(tx, &l); err != nil {
		return db.Line{}, err
	}
	return l, nil
}

func insertLine(tx *gorm.DB, userID, cardID, text string, position *int, now time.Time) (db.Line, error) {
	if _, err := ensureCard(tx, userID, cardID, now); err != nil {
		return db.Line{}, err
	}
	slot := -1
	if position != nil && *position >= 0 && *position < LinesPerCard {
		free, err := slotFree(tx, userID, cardID, *position)
		if err != nil {
			return db.Line{}, err
		}
		if free {
			slot = *position
		}
	}
	if slot < 0 {
		var err error
		if slot, err = freeSlot(tx, userID, cardID); err != nil {
			return db.Line{}, err
		}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return db.Line{}, fmt.Errorf("new line id: %w", err)
	}
	l := db.Line{UserID: userID, ID: id.String(), CardID: cardID, Position: slot, Text: text, Signal: "empty", UpdatedAtMs: now.UnixMilli(), DeviceID: DeviceID}
	if err := putLine(tx, &l); err != nil {
		return db.Line{}, err
	}
	return l, nil
}

// AddLine adds a line with text to cardID, at position when that slot is
// free and otherwise at the first free slot, creating the card if needed.
func AddLine(ctx context.Context, g *gorm.DB, userID, cardID, text string, position *int, now time.Time) (db.Line, error) {
	if strings.TrimSpace(text) == "" {
		return db.Line{}, invalid("text is empty")
	}
	if _, _, err := ParseCardID(cardID); err != nil {
		return db.Line{}, err
	}
	var out db.Line
	err := withUser(ctx, g, userID, func(tx *gorm.DB) error {
		var err error
		out, err = insertLine(tx, userID, cardID, text, position, now)
		return err
	})
	return out, err
}

// UpdateLine changes a line's text, signal, or both. Clients may set the
// signals empty, half, done, and delegated.
func UpdateLine(ctx context.Context, g *gorm.DB, userID, lineID string, text, signal *string, now time.Time) (db.Line, error) {
	switch {
	case text == nil && signal == nil:
		return db.Line{}, invalid("nothing to change")
	case text != nil && strings.TrimSpace(*text) == "":
		return db.Line{}, invalid("text is empty")
	case signal != nil && !settable[*signal]:
		return db.Line{}, invalid("signal must be empty, half, done, or delegated")
	}
	var out db.Line
	err := withUser(ctx, g, userID, func(tx *gorm.DB) error {
		l, err := liveLine(tx, userID, lineID)
		if err != nil {
			return err
		}
		out, err = touch(tx, l, now, func(l *db.Line) {
			if text != nil {
				l.Text = *text
			}
			if signal != nil {
				l.Signal = *signal
			}
		})
		return err
	})
	return out, err
}

// DeleteLine tombstones a line.
func DeleteLine(ctx context.Context, g *gorm.DB, userID, lineID string, now time.Time) (db.Line, error) {
	var out db.Line
	err := withUser(ctx, g, userID, func(tx *gorm.DB) error {
		l, err := liveLine(tx, userID, lineID)
		if err != nil {
			return err
		}
		out, err = touch(tx, l, now, func(l *db.Line) { l.Deleted = true })
		return err
	})
	return out, err
}

// SetCardSignal sets a card's rating from 0 to 3, creating the card if needed.
func SetCardSignal(ctx context.Context, g *gorm.DB, userID, cardID string, n int, now time.Time) (db.Card, error) {
	if n < 0 || n > 3 {
		return db.Card{}, invalid("card_signal must be 0 to 3")
	}
	if _, _, err := ParseCardID(cardID); err != nil {
		return db.Card{}, err
	}
	var out db.Card
	err := withUser(ctx, g, userID, func(tx *gorm.DB) error {
		c, err := ensureCard(tx, userID, cardID, now)
		if err != nil {
			return err
		}
		c.CardSignal = n
		c.UpdatedAtMs = stamp(now, c.UpdatedAtMs)
		c.DeviceID = DeviceID
		if err := putCard(tx, &c); err != nil {
			return err
		}
		out = c
		return nil
	})
	return out, err
}
