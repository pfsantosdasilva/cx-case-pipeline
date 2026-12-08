package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
)

// maxListCases caps GET /v1/agent/cases.
const maxListCases = 200

type caseSummary struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	Category  string    `json:"category"`
	Source    string    `json:"source"`
	Subject   string    `json:"subject"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type listResponse struct {
	Cases []caseSummary `json:"cases"`
}

// listCases answers the agent dashboard: cases newest first, no body text.
// The strong ETag lets the dashboard poll cheaply with If-None-Match.
func (a *api) listCases(w http.ResponseWriter, r *http.Request) {
	var status *cases.Status
	if v := r.URL.Query().Get("status"); v != "" {
		s := cases.Status(v)
		if !s.Valid() {
			badRequest(w, "invalid_status")
			return
		}
		status = &s
	}
	ctx, cancel := context.WithTimeout(r.Context(), a.opts.CaseTimeout)
	defer cancel()
	list, err := a.opts.Cases.List(ctx, status, maxListCases)
	if err != nil {
		a.opts.Logger.Error("list cases for agent", "error", err.Error())
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	resp := listResponse{Cases: make([]caseSummary, 0, len(list))}
	for _, c := range list {
		resp.Cases = append(resp.Cases, caseSummary{
			ID: c.ID, Status: string(c.Status), Category: c.Category, Source: string(c.Source),
			Subject: c.Subject, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
		})
	}
	body, err := json.Marshal(resp)
	if err != nil {
		a.opts.Logger.Error("encode case list", "error", err.Error())
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(body, '\n'))
}

// etagMatches reports whether an If-None-Match header lists etag (or "*").
func etagMatches(header, etag string) bool {
	for _, v := range strings.Split(header, ",") {
		v = strings.TrimSpace(v)
		if v == "*" || strings.TrimPrefix(v, "W/") == etag {
			return true
		}
	}
	return false
}
