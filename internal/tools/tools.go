// Package tools registers the MCP tools for reading and changing cards.
// Assistants read the replies as text, so every id they need is in it.
package tools

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.icco.me/gutil/logging"
	"gorm.io/gorm"

	"go.icco.me/glanced-api/internal/cards"
	"go.icco.me/glanced-api/internal/db"
)

// Instructions tell the assistant how cards and tools fit together.
const Instructions = `Glanced keeps tasks on paper-style cards: one Today card per day, plus running Next and Someday cards. A card holds 10 lines. ` +
	`Card ids are "next", "someday", and "today:YYYY-MM-DD". Dates are the user's local date; ask if you do not know it. ` +
	`Call get_board first to see the cards and the line_ids that other tools take.`

type signal string

var typeSchemas = map[reflect.Type]*jsonschema.Schema{
	reflect.TypeFor[signal](): {Type: "string", Enum: []any{"empty", "half", "done", "delegated"}},
}

var (
	no     = false
	reads  = mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &no}
	adds   = mcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no}
	sets   = mcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: true, OpenWorldHint: &no}
	erases = mcp.ToolAnnotations{OpenWorldHint: &no}
)

type boardIn struct {
	Date string `json:"date" jsonschema:"the user's local date, YYYY-MM-DD"`
}

type cardIn struct {
	CardID string `json:"card_id" jsonschema:"next, someday, or today:YYYY-MM-DD"`
}

type archiveIn struct {
	Before string `json:"before" jsonschema:"list Today cards dated before this date, YYYY-MM-DD"`
	Limit  int    `json:"limit,omitempty" jsonschema:"how many cards, 1 to 366; 60 when left out"`
}

type addIn struct {
	CardID string `json:"card_id" jsonschema:"next, someday, or today:YYYY-MM-DD"`
	Text   string `json:"text" jsonschema:"the task"`
}

type updateIn struct {
	LineID string  `json:"line_id"`
	Text   *string `json:"text,omitempty" jsonschema:"new text; leave out to keep it"`
	Signal signal  `json:"signal,omitempty" jsonschema:"new state; leave out to keep it"`
}

type moveIn struct {
	LineID string `json:"line_id"`
	CardID string `json:"card_id" jsonschema:"the card to move to: next, someday, or today:YYYY-MM-DD"`
}

type carryIn struct {
	FromCardID string   `json:"from_card_id" jsonschema:"the earlier Today card, today:YYYY-MM-DD"`
	ToDate     string   `json:"to_date" jsonschema:"the later date to carry to, YYYY-MM-DD"`
	LineIDs    []string `json:"line_ids" jsonschema:"the unfinished lines to carry"`
}

type rateIn struct {
	CardID     string `json:"card_id" jsonschema:"next, someday, or today:YYYY-MM-DD"`
	CardSignal int    `json:"card_signal" jsonschema:"filled dots, 0 to 3"`
}

type lineIn struct {
	LineID string `json:"line_id"`
}

func isUserError(err error) bool {
	var inv *cards.InvalidError
	return errors.As(err, &inv) || errors.Is(err, cards.ErrCardFull) || errors.Is(err, cards.ErrNotFound)
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

// add registers one tool. Problems the assistant can fix come back as tool
// errors; anything else is logged and reported without details.
func add[In any](srv *mcp.Server, name, title, desc string, ann mcp.ToolAnnotations, call func(ctx context.Context, userID string, in In) (string, error)) {
	schema, err := jsonschema.For[In](&jsonschema.ForOptions{TypeSchemas: typeSchemas})
	if err != nil {
		panic(fmt.Sprintf("schema of %s: %v", name, err))
	}
	ann.Title = title
	tool := &mcp.Tool{Name: name, Title: title, Description: desc, Annotations: &ann, InputSchema: schema}
	mcp.AddTool(srv, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		if req.Extra == nil || req.Extra.TokenInfo == nil || req.Extra.TokenInfo.UserID == "" {
			return nil, nil, errors.New("no signed-in user")
		}
		out, err := call(ctx, req.Extra.TokenInfo.UserID, in)
		if err != nil {
			if !isUserError(err) {
				logging.FromContext(ctx).Errorw("mcp tool failed", "tool", name, "error", err)
				err = errors.New("the server hit an error; try again")
			}
			return nil, nil, err
		}
		return text(out), nil, nil
	})
}

// Register adds every tool to srv.
func Register(srv *mcp.Server, g *gorm.DB) {
	add(srv, "get_board", "Show the board", "Show the Today card for a date plus Next and Someday. When Today is empty, also lists unfinished lines from the last Today card that carry_over can bring forward.", reads,
		func(ctx context.Context, uid string, in boardIn) (string, error) {
			b, err := cards.GetBoard(ctx, g, uid, in.Date)
			if err != nil {
				return "", err
			}
			parts := []string{card(b.Today), card(b.Next), card(b.Someday)}
			if b.CarryOver != nil {
				parts = append(parts, "Unfinished on "+b.CarryOver.From.ID+":\n"+lines(b.CarryOver.Lines))
			}
			return strings.Join(parts, "\n\n"), nil
		})
	add(srv, "get_card", "Show a card", "Show one card and its lines, such as a past Today card.", reads,
		func(ctx context.Context, uid string, in cardIn) (string, error) {
			c, err := cards.GetCard(ctx, g, uid, in.CardID)
			if err != nil {
				return "", err
			}
			return card(c), nil
		})
	add(srv, "list_archive", "List past Today cards", "List past Today cards, newest first, with how many lines were done. Open one with get_card.", reads,
		func(ctx context.Context, uid string, in archiveIn) (string, error) {
			rows, more, err := cards.Archive(ctx, g, uid, in.Before, in.Limit)
			if err != nil {
				return "", err
			}
			if len(rows) == 0 {
				return "No Today cards before " + in.Before + ".", nil
			}
			out := make([]string, 0, len(rows)+1)
			for _, r := range rows {
				out = append(out, fmt.Sprintf("%s: %d of %d done, %d of 3 dots", r.Card.ID, r.Done, r.Total, r.Card.CardSignal))
			}
			if more {
				out = append(out, "There are more; call again with before set to the last date.")
			}
			return strings.Join(out, "\n"), nil
		})
	add(srv, "add_line", "Add a task", "Add a task to the first free line of a card.", adds,
		func(ctx context.Context, uid string, in addIn) (string, error) {
			l, err := cards.AddLine(ctx, g, uid, in.CardID, in.Text, nil, time.Now())
			return changed("Added to "+l.CardID, l, err)
		})
	add(srv, "update_line", "Change a task", "Change a task's text, its state, or both. States: empty (not started), half (in progress), done, delegated.", sets,
		func(ctx context.Context, uid string, in updateIn) (string, error) {
			var sig *string
			if in.Signal != "" {
				s := string(in.Signal)
				sig = &s
			}
			l, err := cards.UpdateLine(ctx, g, uid, in.LineID, in.Text, sig, time.Now())
			return changed("Updated on "+l.CardID, l, err)
		})
	add(srv, "move_line", "Move a task", "Move a task to the first free line of another card.", adds,
		func(ctx context.Context, uid string, in moveIn) (string, error) {
			l, err := cards.MoveLine(ctx, g, uid, in.LineID, in.CardID, time.Now())
			return changed("Moved to "+l.CardID, l, err)
		})
	add(srv, "carry_over", "Carry tasks forward", "Copy unfinished lines from an earlier Today card to a later one and mark the originals as migrated. Finished lines are skipped.", adds,
		func(ctx context.Context, uid string, in carryIn) (string, error) {
			copies, err := cards.CarryOver(ctx, g, uid, in.FromCardID, in.ToDate, in.LineIDs, time.Now())
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Carried %d to today:%s:\n%s", len(copies), in.ToDate, lines(copies)), nil
		})
	add(srv, "set_card_signal", "Rate a card", "Set how many of the three dots at the top of a card are filled.", sets,
		func(ctx context.Context, uid string, in rateIn) (string, error) {
			c, err := cards.SetCardSignal(ctx, g, uid, in.CardID, in.CardSignal, time.Now())
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("%s now has %d of 3 dots.", c.ID, c.CardSignal), nil
		})
	add(srv, "delete_line", "Delete a task", "Delete a task for good. To finish one, use update_line with signal done instead.", erases,
		func(ctx context.Context, uid string, in lineIn) (string, error) {
			l, err := cards.DeleteLine(ctx, g, uid, in.LineID, time.Now())
			return changed("Deleted from "+l.CardID, l, err)
		})
}

func changed(what string, l db.Line, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return what + ": " + line(l), nil
}

func line(l db.Line) string {
	return fmt.Sprintf("[%s] %q line_id=%s", l.Signal, l.Text, l.ID)
}

func lines(ls []db.Line) string {
	if len(ls) == 0 {
		return "(no lines)"
	}
	out := make([]string, 0, len(ls))
	for _, l := range ls {
		out = append(out, "- "+line(l))
	}
	return strings.Join(out, "\n")
}

func card(c cards.CardLines) string {
	return fmt.Sprintf("%s (%d of 3 dots)\n%s", c.Card.ID, c.Card.CardSignal, lines(c.Lines))
}
