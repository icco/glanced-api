// Package cards reads and changes Today, Next, and Someday cards for the web
// UI and MCP tools, following the same rules as the phone's card repository.
package cards

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"go.icco.me/glanced-api/internal/db"
)

// LinesPerCard is how many slots a card has. Positions at or above it are overflow.
const LinesPerCard = 10

// DeviceID is the device_id stamped on every row written through this package.
const DeviceID = "web"

// ErrNotFound is returned for a line that is missing, deleted, or owned by someone else.
var ErrNotFound = errors.New("not found")

// ErrCardFull is returned when a card has no free slot.
var ErrCardFull = errors.New("card is full")

// InvalidError reports a request the card rules reject.
type InvalidError struct{ Reason string }

func (e *InvalidError) Error() string { return e.Reason }

func invalid(format string, a ...any) error {
	return &InvalidError{Reason: fmt.Sprintf(format, a...)}
}

// CardLines is one card with its live lines.
type CardLines struct {
	Card  db.Card   `json:"card"`
	Lines []db.Line `json:"lines"`
}

// CarryOffer is an earlier Today card and its unfinished lines.
type CarryOffer struct {
	From  db.Card   `json:"from"`
	Lines []db.Line `json:"lines"`
}

// Board is the Today card for a date plus Next and Someday.
type Board struct {
	Today     CardLines   `json:"today"`
	Next      CardLines   `json:"next"`
	Someday   CardLines   `json:"someday"`
	CarryOver *CarryOffer `json:"carry_over"`
}

// ArchiveRow is a past Today card with its done and total line counts.
type ArchiveRow struct {
	Card  db.Card `json:"card"`
	Done  int     `json:"done"`
	Total int     `json:"total"`
}

// ParseCardID splits a card id into its kind and date. Only "next",
// "someday", and "today:YYYY-MM-DD" with a real date are valid.
func ParseCardID(id string) (kind string, date *string, err error) {
	if id == "next" || id == "someday" {
		return id, nil, nil
	}
	d, ok := strings.CutPrefix(id, "today:")
	if !ok || !validDate(d) {
		return "", nil, invalid("invalid card id %q", id)
	}
	return "today", &d, nil
}

func validDate(s string) bool {
	t, err := time.Parse(time.DateOnly, s)
	return err == nil && t.Format(time.DateOnly) == s
}

func checkDate(name, s string) error {
	if !validDate(s) {
		return invalid("%s must be YYYY-MM-DD", name)
	}
	return nil
}
