package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
)

// CaseReader is the read side of the case store used by the agent API.
type CaseReader interface {
	Get(ctx context.Context, id string) (cases.Case, error)
	ListHistory(ctx context.Context, caseID string) ([]cases.HistoryEntry, error)
}

type caseView struct {
	ID            string    `json:"id"`
	Status        string    `json:"status"`
	Category      string    `json:"category"`
	Source        string    `json:"source"`
	Subject       string    `json:"subject"`
	Body          string    `json:"body"`
	CustomerEmail string    `json:"customer_email,omitempty"`
	ExternalRef   string    `json:"external_ref,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type historyView struct {
	ID    string            `json:"id"`
	At    time.Time         `json:"at"`
	Kind  string            `json:"kind"`
	Actor string            `json:"actor"`
	Data  map[string]string `json:"data"`
}

type agentCaseResponse struct {
	Case    caseView      `json:"case"`
	History []historyView `json:"history"`
}

func (a *api) agentCase(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !cases.ValidID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_id"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), a.opts.CaseTimeout)
	defer cancel()
	c, err := a.opts.Cases.Get(ctx, id)
	if errors.Is(err, cases.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	var hist []cases.HistoryEntry
	if err == nil {
		hist, err = a.opts.Cases.ListHistory(ctx, id)
	}
	if err != nil {
		a.opts.Logger.Error("load case for agent", "case_id", id, "error", err.Error())
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	resp := agentCaseResponse{
		Case: caseView{
			ID: c.ID, Status: string(c.Status), Category: c.Category, Source: string(c.Source),
			Subject: c.Subject, Body: c.Body, CustomerEmail: c.CustomerEmail, ExternalRef: c.ExternalRef,
			CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
		},
		History: make([]historyView, 0, len(hist)),
	}
	for _, e := range hist {
		data := e.Data
		if data == nil {
			data = map[string]string{}
		}
		resp.History = append(resp.History, historyView{ID: e.ID, At: e.At, Kind: e.Kind, Actor: e.Actor, Data: data})
	}
	writeJSON(w, http.StatusOK, resp)
}
