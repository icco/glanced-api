package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"go.icco.me/gutil/logging"
	"go.icco.me/gutil/render"

	"go.icco.me/glanced-api/internal/auth"
	"go.icco.me/glanced-api/internal/cards"
	"go.icco.me/glanced-api/internal/syncer"
)

func (h *handler) cardRoutes(r chi.Router) {
	r.Get("/v1/board", h.board)
	r.Get("/v1/archive", h.archive)
	r.Get("/v1/cards/{id}", h.card)
	r.Post("/v1/cards/{id}/lines", h.addLine)
	r.Put("/v1/cards/{id}/signal", h.setCardSignal)
	r.Patch("/v1/lines/{id}", h.updateLine)
	r.Post("/v1/lines/{id}/move", h.moveLine)
	r.Delete("/v1/lines/{id}", h.deleteLine)
	r.Post("/v1/carry-over", h.carryOver)
}

func reply(w http.ResponseWriter, r *http.Request, status int, v any) {
	render.JSON(logging.FromContext(r.Context()), w, status, v)
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		fail(w, r, http.StatusBadRequest, "invalid json")
		return false
	}
	return true
}

// pathID returns the {id} segment, unescaped so that clients may send
// "today%3A2026-12-02".
func pathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	// chi matches on RawPath when it is set, so only then is the param still escaped.
	if r.URL.RawPath == "" {
		return chi.URLParam(r, "id"), true
	}
	id, err := url.PathUnescape(chi.URLParam(r, "id"))
	if err != nil {
		fail(w, r, http.StatusBadRequest, "invalid id")
		return "", false
	}
	return id, true
}

func cardFail(w http.ResponseWriter, r *http.Request, err error) {
	var inv *cards.InvalidError
	switch {
	case errors.As(err, &inv):
		fail(w, r, http.StatusBadRequest, inv.Reason)
	case errors.Is(err, cards.ErrNotFound):
		fail(w, r, http.StatusNotFound, "not found")
	case errors.Is(err, cards.ErrCardFull):
		fail(w, r, http.StatusConflict, "card is full")
	case errors.Is(err, syncer.ErrUnknownUser):
		fail(w, r, http.StatusUnauthorized, "unauthorized")
	default:
		internal(w, r, err)
	}
}

func (h *handler) board(w http.ResponseWriter, r *http.Request) {
	b, err := cards.GetBoard(r.Context(), h.g, auth.UserID(r.Context()), r.URL.Query().Get("date"))
	if err != nil {
		cardFail(w, r, err)
		return
	}
	reply(w, r, http.StatusOK, b)
}

func (h *handler) archive(w http.ResponseWriter, r *http.Request) {
	limit := 0
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			fail(w, r, http.StatusBadRequest, "invalid limit")
			return
		}
		limit = n
	}
	rows, more, err := cards.Archive(r.Context(), h.g, auth.UserID(r.Context()), r.URL.Query().Get("before"), limit)
	if err != nil {
		cardFail(w, r, err)
		return
	}
	reply(w, r, http.StatusOK, map[string]any{"cards": rows, "more": more})
}

func (h *handler) card(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	c, err := cards.GetCard(r.Context(), h.g, auth.UserID(r.Context()), id)
	if err != nil {
		cardFail(w, r, err)
		return
	}
	reply(w, r, http.StatusOK, c)
}

func (h *handler) addLine(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		Text     string `json:"text"`
		Position *int   `json:"position"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	l, err := cards.AddLine(r.Context(), h.g, auth.UserID(r.Context()), id, in.Text, in.Position, time.Now())
	if err != nil {
		cardFail(w, r, err)
		return
	}
	reply(w, r, http.StatusCreated, l)
}

func (h *handler) setCardSignal(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		CardSignal *int `json:"card_signal"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.CardSignal == nil {
		fail(w, r, http.StatusBadRequest, "card_signal is required")
		return
	}
	c, err := cards.SetCardSignal(r.Context(), h.g, auth.UserID(r.Context()), id, *in.CardSignal, time.Now())
	if err != nil {
		cardFail(w, r, err)
		return
	}
	reply(w, r, http.StatusOK, c)
}

func (h *handler) updateLine(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		Text   *string `json:"text"`
		Signal *string `json:"signal"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	l, err := cards.UpdateLine(r.Context(), h.g, auth.UserID(r.Context()), id, in.Text, in.Signal, time.Now())
	if err != nil {
		cardFail(w, r, err)
		return
	}
	reply(w, r, http.StatusOK, l)
}

func (h *handler) moveLine(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		CardID string `json:"card_id"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	l, err := cards.MoveLine(r.Context(), h.g, auth.UserID(r.Context()), id, in.CardID, time.Now())
	if err != nil {
		cardFail(w, r, err)
		return
	}
	reply(w, r, http.StatusOK, l)
}

func (h *handler) deleteLine(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, err := cards.DeleteLine(r.Context(), h.g, auth.UserID(r.Context()), id, time.Now()); err != nil {
		cardFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) carryOver(w http.ResponseWriter, r *http.Request) {
	var in struct {
		FromCardID string   `json:"from_card_id"`
		ToDate     string   `json:"to_date"`
		LineIDs    []string `json:"line_ids"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	copies, err := cards.CarryOver(r.Context(), h.g, auth.UserID(r.Context()), in.FromCardID, in.ToDate, in.LineIDs, time.Now())
	if err != nil {
		cardFail(w, r, err)
		return
	}
	reply(w, r, http.StatusOK, map[string]any{"lines": copies})
}
