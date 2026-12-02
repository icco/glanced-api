package cards

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"go.icco.me/glanced-api/internal/db"
)

const (
	defaultArchiveLimit = 60
	maxArchiveLimit     = 366
)

// storedCard returns the card row with id, live or not, and whether it exists.
func storedCard(tx *gorm.DB, userID, id string) (db.Card, bool, error) {
	var c db.Card
	err := tx.Where("user_id = ? AND id = ?", userID, id).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return c, false, nil
	}
	if err != nil {
		return c, false, fmt.Errorf("load card %q: %w", id, err)
	}
	return c, true, nil
}

// cardOrZero returns the live card with id, or an unsaved zero card.
func cardOrZero(tx *gorm.DB, userID, id string) (db.Card, error) {
	kind, date, err := ParseCardID(id)
	if err != nil {
		return db.Card{}, err
	}
	c, ok, err := storedCard(tx, userID, id)
	if err != nil {
		return db.Card{}, err
	}
	if ok && !c.Deleted {
		return c, nil
	}
	return db.Card{UserID: userID, ID: id, Kind: kind, Date: date}, nil
}

func liveLines(tx *gorm.DB, userID, cardID string, signals ...string) ([]db.Line, error) {
	q := tx.Where("user_id = ? AND card_id = ? AND deleted = false", userID, cardID)
	if len(signals) > 0 {
		q = q.Where("signal IN ?", signals)
	}
	lines := []db.Line{}
	if err := q.Order("position, updated_at, id").Find(&lines).Error; err != nil {
		return nil, fmt.Errorf("load lines of %q: %w", cardID, err)
	}
	return lines, nil
}

func cardLines(tx *gorm.DB, userID, id string) (CardLines, error) {
	c, err := cardOrZero(tx, userID, id)
	if err != nil {
		return CardLines{}, err
	}
	lines, err := liveLines(tx, userID, id)
	if err != nil {
		return CardLines{}, err
	}
	return CardLines{Card: c, Lines: lines}, nil
}

// GetCard returns the card with cardID and its live lines. A card that is
// missing or deleted comes back as a zero card; reads never create rows.
func GetCard(ctx context.Context, g *gorm.DB, userID, cardID string) (CardLines, error) {
	return cardLines(g.WithContext(ctx), userID, cardID)
}

// GetBoard returns the Today card for date, Next, and Someday. When the Today
// card has no lines, it also offers the unfinished lines of the most recent
// earlier Today card.
func GetBoard(ctx context.Context, g *gorm.DB, userID, date string) (Board, error) {
	if err := checkDate("date", date); err != nil {
		return Board{}, err
	}
	tx := g.WithContext(ctx)
	var b Board
	var err error
	if b.Today, err = cardLines(tx, userID, "today:"+date); err != nil {
		return Board{}, err
	}
	if b.Next, err = cardLines(tx, userID, "next"); err != nil {
		return Board{}, err
	}
	if b.Someday, err = cardLines(tx, userID, "someday"); err != nil {
		return Board{}, err
	}
	if len(b.Today.Lines) > 0 {
		return b, nil
	}
	var prev db.Card
	err = tx.Where("user_id = ? AND kind = 'today' AND deleted = false AND date < ?", userID, date).
		Order("date DESC").Take(&prev).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return b, nil
	}
	if err != nil {
		return Board{}, fmt.Errorf("load previous today card: %w", err)
	}
	open, err := liveLines(tx, userID, prev.ID, "empty", "half")
	if err != nil {
		return Board{}, err
	}
	if len(open) > 0 {
		b.CarryOver = &CarryOffer{From: prev, Lines: open}
	}
	return b, nil
}

// Archive returns live Today cards dated before before, newest first, and
// whether more remain. A limit of 0 means 60; limits are capped at 366.
func Archive(ctx context.Context, g *gorm.DB, userID, before string, limit int) (rows []ArchiveRow, more bool, err error) {
	if err := checkDate("before", before); err != nil {
		return nil, false, err
	}
	if limit == 0 {
		limit = defaultArchiveLimit
	}
	limit = max(1, min(limit, maxArchiveLimit))
	var scanned []struct {
		db.Card `gorm:"embedded"`
		Done    int
		Total   int
	}
	err = g.WithContext(ctx).Raw(`SELECT c.*, COUNT(l.id) AS total,
		COALESCE(SUM(CASE WHEN l.signal = 'done' THEN 1 ELSE 0 END), 0) AS done
		FROM cards c LEFT JOIN lines l ON l.user_id = c.user_id AND l.card_id = c.id AND l.deleted = false
		WHERE c.user_id = ? AND c.kind = 'today' AND c.deleted = false AND c.date < ?
		GROUP BY c.user_id, c.id ORDER BY c.date DESC LIMIT ?`, userID, before, limit+1).Scan(&scanned).Error
	if err != nil {
		return nil, false, fmt.Errorf("load archive: %w", err)
	}
	more = len(scanned) > limit
	if more {
		scanned = scanned[:limit]
	}
	rows = make([]ArchiveRow, 0, len(scanned))
	for _, s := range scanned {
		rows = append(rows, ArchiveRow{Card: s.Card, Done: s.Done, Total: s.Total})
	}
	return rows, more, nil
}
