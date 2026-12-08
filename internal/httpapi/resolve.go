package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
)

const (
	maxResolveBody      = 8 << 10
	maxResolutionRunes  = 2000
	maxResolvedByLength = 254
	accessEmailHeader   = "Cf-Access-Authenticated-User-Email"
	defaultResolvedBy   = "agent"
)

type resolveRequest struct {
	Resolution string `json:"resolution"`
}

func badRequest(w http.ResponseWriter, code string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": code})
}

// resolvedBy names who resolved the case. Cloudflare Access sets the email
// header (requests only reach the app through Cloudflare, see RequireOrigin);
// in-app agent authentication replaces this in a later change.
func resolvedBy(r *http.Request) string {
	v := strings.TrimSpace(r.Header.Get(accessEmailHeader))
	if v == "" {
		return defaultResolvedBy
	}
	if len(v) > maxResolvedByLength {
		v = strings.ToValidUTF8(v[:maxResolvedByLength], "")
	}
	return v
}

// resolveCase moves a case to resolved. It writes the history entry first
// (its ID is derived from the case, so concurrent or repeated calls share one
// entry), then makes the status change under a version condition; a lost race
// or a repeat call on a resolved case answers 200 without writing again.
func (a *api) resolveCase(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !cases.ValidID(id) {
		badRequest(w, "invalid_id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxResolveBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var req resolveRequest
	if err := dec.Decode(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body_too_large"})
			return
		}
		badRequest(w, "invalid_json")
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		badRequest(w, "invalid_json")
		return
	}
	resolution := strings.TrimSpace(req.Resolution)
	if n := utf8.RuneCountInString(resolution); n < 1 || n > maxResolutionRunes {
		badRequest(w, "invalid_resolution")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), a.opts.CaseTimeout)
	defer cancel()
	c, err := a.opts.Cases.Get(ctx, id)
	if errors.Is(err, cases.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if err != nil {
		a.internalError(w, "load case to resolve", id, err)
		return
	}
	if c.Status == cases.StatusResolved {
		a.writeCaseView(ctx, w, c)
		return
	}
	if !cases.CanTransition(c.Status, cases.StatusResolved) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not_resolvable"})
		return
	}

	by := resolvedBy(r)
	now := time.Now().UTC()
	err = a.opts.Cases.AppendHistory(ctx, cases.HistoryEntry{
		CaseID: id,
		ID:     cases.DeterministicEntryID(c.UpdatedAt, id, cases.KindResolved),
		At:     now, Kind: cases.KindResolved, Actor: "agent:" + actorName(by),
		Data: map[string]string{"resolution": resolution, "resolved_by": by, "from": string(c.Status)},
	})
	if err != nil && !errors.Is(err, cases.ErrAlreadyExists) {
		a.internalError(w, "append resolved history", id, err)
		return
	}
	updated, err := a.opts.Cases.UpdateStatus(ctx, id, c.Version, cases.StatusResolved, now)
	if errors.Is(err, cases.ErrConflict) || errors.Is(err, cases.ErrInvalidTransition) {
		// Another request got there first: answer with the current state.
		cur, gerr := a.opts.Cases.Get(ctx, id)
		if gerr != nil {
			a.internalError(w, "reload case after resolve conflict", id, gerr)
			return
		}
		if cur.Status != cases.StatusResolved {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "conflict"})
			return
		}
		updated, err = cur, nil
	}
	if err != nil {
		a.internalError(w, "resolve case", id, err)
		return
	}
	a.writeCaseView(ctx, w, updated)
}

// actorName makes a history actor suffix from resolved_by (max 64 chars).
func actorName(by string) string {
	if len(by) > 64 {
		by = strings.ToValidUTF8(by[:64], "")
	}
	return by
}
