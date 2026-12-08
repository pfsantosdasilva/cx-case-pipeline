// Package tools holds the read-only tools the classifier may call before it
// answers. They run over embedded, obviously fake demo data: no writes, no
// network, no AWS. It does not import the classify package.
package tools

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"
)

// MaxResultBytes caps the size of one tool result.
const MaxResultBytes = 2 << 10

const (
	maxIncidents    = 10
	incidentsWindow = 24 * time.Hour
)

// ErrTool marks an error that is safe to show to the model (bad input, not
// found, unknown tool). Any other error from Call is internal.
var ErrTool = errors.New("tool error")

//go:embed seed.json
var seedJSON []byte

var (
	accountIDRe = regexp.MustCompile(`^ACC-\d{4,8}$`)
	orderIDRe   = regexp.MustCompile(`^ORD-\d{4,8}$`)
	serviceRe   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

// Spec describes a tool to the model.
type Spec struct {
	Name        string
	Description string
	Schema      json.RawMessage // JSON Schema of the input object
}

// Account is the get_account result.
type Account struct {
	ID               string `json:"id"`
	Plan             string `json:"plan"`
	Status           string `json:"status"`
	OpenBalanceCents int    `json:"open_balance_cents"`
}

type orderSeed struct {
	ID              string `json:"id"`
	AccountID       string `json:"account_id"`
	Status          string `json:"status"`
	AmountCents     int    `json:"amount_cents"`
	ShippedHoursAgo *int   `json:"shipped_hours_ago"`
}

// Order is the get_order result.
type Order struct {
	ID          string     `json:"id"`
	AccountID   string     `json:"account_id"`
	Status      string     `json:"status"`
	AmountCents int        `json:"amount_cents"`
	ShippedAt   *time.Time `json:"shipped_at"`
}

type incidentSeed struct {
	ID                string `json:"id"`
	Service           string `json:"service"`
	Title             string `json:"title"`
	Status            string `json:"status"`
	StartedMinutesAgo int    `json:"started_minutes_ago"`
}

// Incident is one entry of the recent_incidents result.
type Incident struct {
	ID        string    `json:"id"`
	Service   string    `json:"service"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
}

type seedData struct {
	Accounts  []Account      `json:"accounts"`
	Orders    []orderSeed    `json:"orders"`
	Incidents []incidentSeed `json:"incidents"`
}

// Registry is the set of read-only tools.
type Registry struct {
	now       func() time.Time
	accounts  map[string]Account
	orders    map[string]orderSeed
	incidents []incidentSeed
}

// NewRegistry loads the embedded seed data. now is the clock used to place
// the seeded timestamps (they are stored as offsets so they stay recent).
func NewRegistry(now func() time.Time) (*Registry, error) {
	var d seedData
	if err := json.Unmarshal(seedJSON, &d); err != nil {
		return nil, fmt.Errorf("decode tool seed data: %w", err)
	}
	r := &Registry{now: now, accounts: map[string]Account{}, orders: map[string]orderSeed{}, incidents: d.Incidents}
	for _, a := range d.Accounts {
		r.accounts[a.ID] = a
	}
	for _, o := range d.Orders {
		r.orders[o.ID] = o
	}
	return r, nil
}

// Specs lists the tools, in a stable order.
func (r *Registry) Specs() []Spec {
	idSchema := func(name, pattern, desc string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{%q:{"type":"string","pattern":%q,"description":%q}},"required":[%q],"additionalProperties":false}`, name, pattern, desc, name))
	}
	return []Spec{
		{"get_account", "Look up a customer account: plan, status and open balance (cents).",
			idSchema("account_id", accountIDRe.String(), "Account ID like ACC-1001")},
		{"get_order", "Look up an order: status, amount (cents), account_id and shipped_at.",
			idSchema("order_id", orderIDRe.String(), "Order ID like ORD-5001")},
		{"recent_incidents", "List service incidents that started in the last 24 hours, optionally for one service.",
			json.RawMessage(`{"type":"object","properties":{"service":{"type":"string","description":"Service name, e.g. payments"}},"additionalProperties":false}`)},
	}
}

func toolErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrTool, fmt.Sprintf(format, args...))
}

// strictDecode decodes input into v rejecting unknown fields and trailing data.
func strictDecode(input json.RawMessage, v any) error {
	if len(bytes.TrimSpace(input)) == 0 {
		input = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return toolErr("invalid input: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return toolErr("invalid input: trailing data")
	}
	return nil
}

// Call runs the named tool. Errors wrapping ErrTool are meant for the model;
// the result is valid JSON of at most MaxResultBytes.
func (r *Registry) Call(ctx context.Context, name string, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out any
	var err error
	switch name {
	case "get_account":
		out, err = r.getAccount(input)
	case "get_order":
		out, err = r.getOrder(input)
	case "recent_incidents":
		out, err = r.recentIncidents(input)
	default:
		return nil, toolErr("unknown tool %q", truncate(name, 40))
	}
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("marshal tool result: %w", err)
	}
	if len(raw) > MaxResultBytes {
		return nil, toolErr("result too large")
	}
	return raw, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func (r *Registry) getAccount(input json.RawMessage) (any, error) {
	var in struct {
		AccountID string `json:"account_id"`
	}
	if err := strictDecode(input, &in); err != nil {
		return nil, err
	}
	if !accountIDRe.MatchString(in.AccountID) {
		return nil, toolErr("account_id must look like ACC-1001")
	}
	a, ok := r.accounts[in.AccountID]
	if !ok {
		return nil, toolErr("account not found")
	}
	return a, nil
}

func (r *Registry) getOrder(input json.RawMessage) (any, error) {
	var in struct {
		OrderID string `json:"order_id"`
	}
	if err := strictDecode(input, &in); err != nil {
		return nil, err
	}
	if !orderIDRe.MatchString(in.OrderID) {
		return nil, toolErr("order_id must look like ORD-5001")
	}
	o, ok := r.orders[in.OrderID]
	if !ok {
		return nil, toolErr("order not found")
	}
	res := Order{ID: o.ID, AccountID: o.AccountID, Status: o.Status, AmountCents: o.AmountCents}
	if o.ShippedHoursAgo != nil {
		t := r.now().UTC().Add(-time.Duration(*o.ShippedHoursAgo) * time.Hour).Truncate(time.Second)
		res.ShippedAt = &t
	}
	return res, nil
}

func (r *Registry) recentIncidents(input json.RawMessage) (any, error) {
	var in struct {
		Service string `json:"service"`
	}
	if err := strictDecode(input, &in); err != nil {
		return nil, err
	}
	if in.Service != "" && !serviceRe.MatchString(in.Service) {
		return nil, toolErr("service must be a lowercase name like payments")
	}
	now := r.now().UTC()
	res := []Incident{}
	for _, i := range r.incidents {
		started := now.Add(-time.Duration(i.StartedMinutesAgo) * time.Minute)
		if now.Sub(started) > incidentsWindow || (in.Service != "" && i.Service != in.Service) {
			continue
		}
		if len(res) == maxIncidents {
			break
		}
		res = append(res, Incident{ID: i.ID, Service: i.Service, Title: i.Title, Status: i.Status, StartedAt: started.Truncate(time.Second)})
	}
	return map[string]any{"incidents": res}, nil
}
