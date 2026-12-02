package cards

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"go.icco.me/glanced-api/internal/db"
)

// MoveLine moves a line to the first free slot of cardID, creating that card
// if needed.
func MoveLine(ctx context.Context, g *gorm.DB, userID, lineID, cardID string, now time.Time) (db.Line, error) {
	if _, _, err := ParseCardID(cardID); err != nil {
		return db.Line{}, err
	}
	var out db.Line
	err := withUser(ctx, g, userID, func(tx *gorm.DB) error {
		l, err := liveLine(tx, userID, lineID)
		if err != nil {
			return err
		}
		if l.CardID == cardID {
			return invalid("line is already on %q", cardID)
		}
		if _, err := ensureCard(tx, userID, cardID, now); err != nil {
			return err
		}
		slot, err := freeSlot(tx, userID, cardID)
		if err != nil {
			return err
		}
		out, err = touch(tx, l, now, func(l *db.Line) {
			l.CardID = cardID
			l.Position = slot
		})
		return err
	})
	return out, err
}

// CarryOver copies the open lines among lineIDs from an earlier Today card to
// the Today card for toDate and marks each original as migrated to its copy.
// Lines already finished, migrated, or deleted are skipped. It returns the
// new copies.
func CarryOver(ctx context.Context, g *gorm.DB, userID, fromCardID, toDate string, lineIDs []string, now time.Time) ([]db.Line, error) {
	kind, from, err := ParseCardID(fromCardID)
	if err != nil {
		return nil, err
	}
	if kind != "today" {
		return nil, invalid("from_card_id must be a Today card")
	}
	if err := checkDate("to_date", toDate); err != nil {
		return nil, err
	}
	if *from >= toDate {
		return nil, invalid("to_date must be after %s", *from)
	}
	toCardID := "today:" + toDate
	var copies []db.Line
	err = withUser(ctx, g, userID, func(tx *gorm.DB) error {
		copies = []db.Line{}
		for _, id := range lineIDs {
			var l db.Line
			err := tx.Where("user_id = ? AND id = ?", userID, id).Take(&l).Error
			if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && l.CardID != fromCardID) {
				return invalid("line %q is not on %q", id, fromCardID)
			}
			if err != nil {
				return fmt.Errorf("load line %q: %w", id, err)
			}
			if l.Deleted || (l.Signal != "empty" && l.Signal != "half") {
				continue
			}
			c, err := insertLine(tx, userID, toCardID, l.Text, nil, now)
			if err != nil {
				return err
			}
			if _, err := touch(tx, l, now, func(l *db.Line) {
				l.Signal = "migrated"
				l.MigratedTo = &c.ID
			}); err != nil {
				return err
			}
			copies = append(copies, c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return copies, nil
}
