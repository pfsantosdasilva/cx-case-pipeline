package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/cases"
)

// MaxBodyBytes caps the webhook request body.
const MaxBodyBytes = 64 << 10

// Enqueuer puts a case ID on the processing queue.
type Enqueuer interface {
	Enqueue(ctx context.Context, caseID string) error
}

// Handler serves POST /v1/webhooks/cases.
type Handler struct {
	Repo    cases.Repository
	Queue   Enqueuer
	Secret  []byte
	Now     cases.Clock   // default time.Now
	Timeout time.Duration // per outbound call, default 3s
	Logger  *slog.Logger  // default slog.Default
}

type payload struct {
	ExternalRef   string `json:"external_ref"`
	Subject       string `json:"subject"`
	Body          string `json:"body"`
	CustomerEmail string `json:"customer_email"`
}

type apiError struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Details []string `json:"details,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code, msg string, details ...string) {
	writeJSON(w, status, map[string]apiError{"error": {Code: code, Message: msg, Details: details}})
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now, timeout, log := h.Now, h.Timeout, h.Logger
	if now == nil {
		now = time.Now
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			fail(w, http.StatusRequestEntityTooLarge, "payload_too_large", "Request body is too large")
			return
		}
		fail(w, http.StatusBadRequest, "invalid_request", "Could not read request body")
		return
	}
	if err := Verify(h.Secret, r.Header.Get(HeaderTimestamp), r.Header.Get(HeaderSignature), raw, now()); err != nil {
		fail(w, http.StatusUnauthorized, "unauthorized", "Invalid or missing signature")
		return
	}

	var p payload
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil || dec.More() {
		fail(w, http.StatusBadRequest, "invalid_json", "Body must be one JSON object with known fields only")
		return
	}
	ref := strings.TrimSpace(p.ExternalRef)
	if ref == "" {
		fail(w, http.StatusBadRequest, "validation_failed", "Invalid case", "external_ref is required")
		return
	}
	c, err := cases.New(cases.NewInput{
		ID:            cases.DeterministicID(cases.SourceWebhook, ref),
		Source:        cases.SourceWebhook,
		Subject:       p.Subject,
		Body:          p.Body,
		CustomerEmail: p.CustomerEmail,
		ExternalRef:   ref,
	}, now, nil)
	if err != nil {
		fail(w, http.StatusBadRequest, "validation_failed", "Invalid case", strings.Split(err.Error(), "\n")...)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	res, ok := store(ctx, w, h.Repo, h.Queue, log, c)
	if !ok {
		return
	}
	if res.Duplicate {
		writeJSON(w, http.StatusOK, map[string]any{"id": c.ID, "duplicate": true})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"id": c.ID})
}
