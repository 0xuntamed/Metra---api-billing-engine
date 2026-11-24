// Package demo runs the Phase 5 demo against a running API, over HTTP only:
// seed data, draft invoices, explain a line, simulate a new plan version,
// and finalize (docs/demo.md). It needs a fresh tenant's API key.
package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/money"
)

// Options configure a run.
type Options struct {
	// BaseURL is the API, such as http://localhost:8080.
	BaseURL string
	APIKey  string
	// Now is the client's clock: the demo bills the month before it.
	Now time.Time
	// SettleWait is how long to wait after sending events before drafting,
	// so the draft's cutoff (database time minus the settle delay) covers
	// them. The server's default settle delay is 5 s.
	SettleWait time.Duration
	// Timeout bounds each wait on the worker: the simulation, and rollups
	// catching up before finalize.
	Timeout time.Duration
	// DashboardURL, if set, is printed with links into the dashboard.
	DashboardURL string
	Out          io.Writer
	HTTP         *http.Client
}

// Result is what the demo did, for tests and for the summary.
type Result struct {
	Period       ingest.Month
	Currency     string
	Events       int
	Drafts       map[string]Invoice
	Explained    Explain
	Simulation   Simulation
	Finalized    Invoice
	FinalizeWait int // finalize attempts refused with rollups_behind
}

// Customers are the demo's customers, with how heavily each uses the API.
var Customers = []struct {
	ID, Name string
	Tokens   int // typical tokens per call
	Calls    int // most calls in an hour
}{
	{"cus_acme", "Acme Corp", 9000, 3},
	{"cus_globex", "Globex", 2500, 3},
	{"cus_initech", "Initech", 400, 2},
}

const (
	planKey        = "pro"
	batchSize      = 1000
	pollInterval   = time.Second
	focusCustomer  = "cus_acme"
	explainedMeter = "tokens"
)

var currentVersion = map[string]any{
	"minimum_commit": "100",
	"components": []any{
		map[string]any{"name": "Platform fee", "model": "flat", "amount": "49"},
		map[string]any{"name": "Tokens", "model": "graduated", "meter": "tokens", "included": "100000", "tiers": []any{
			map[string]any{"up_to": "1000000", "unit_price": "0.0002"},
			map[string]any{"up_to": nil, "unit_price": "0.0001"},
		}},
		map[string]any{"name": "API calls", "model": "per_unit", "meter": "calls", "unit_price": "0.002"},
	},
	"limits": []any{map[string]any{"meter": "tokens", "soft_limit": "4000000", "hard_limit": "6000000"}},
}

// candidateVersion raises the platform fee, prices tokens by volume, cuts
// the call price, and drops the commit.
var candidateVersion = map[string]any{
	"minimum_commit": nil,
	"components": []any{
		map[string]any{"name": "Platform fee", "model": "flat", "amount": "79"},
		map[string]any{"name": "Tokens", "model": "volume", "meter": "tokens", "included": "100000", "tiers": []any{
			map[string]any{"up_to": "1000000", "unit_price": "0.00018"},
			map[string]any{"up_to": nil, "unit_price": "0.00008"},
		}},
		map[string]any{"name": "API calls", "model": "per_unit", "meter": "calls", "unit_price": "0.0015"},
	},
	"limits": []any{map[string]any{"meter": "tokens", "soft_limit": "4000000", "hard_limit": "6000000"}},
}

// Run runs the demo and prints each step to opts.Out.
func Run(ctx context.Context, opts Options) (Result, error) {
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{Timeout: 60 * time.Second}
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 2 * time.Minute
	}
	d := &runner{opts: opts, c: client{base: strings.TrimRight(opts.BaseURL, "/"), key: opts.APIKey, http: opts.HTTP}}
	res := Result{Period: ingest.MonthOf(opts.Now).Add(-1), Drafts: map[string]Invoice{}}

	steps := []struct {
		title string
		fn    func(context.Context, *Result) error
	}{
		{"Seed meters, a plan, customers and a month of usage", d.seed},
		{"Draft each customer's invoice", d.draft},
		{"Explain a line", d.explain},
		{"Simulate a new plan version", d.simulate},
		{"Finalize an invoice", d.finalize},
	}
	for i, s := range steps {
		d.printf("\n%d/%d %s\n", i+1, len(steps), s.title)
		if err := s.fn(ctx, &res); err != nil {
			return res, fmt.Errorf("%s: %w", strings.ToLower(s.title[:1])+s.title[1:], err)
		}
	}
	d.printf("\nDone.\n")
	return res, nil
}

type runner struct {
	opts Options
	c    client
}

func (d *runner) printf(format string, args ...any) {
	if d.opts.Out != nil {
		_, _ = fmt.Fprintf(d.opts.Out, format, args...)
	}
}

func (d *runner) seed(ctx context.Context, res *Result) error {
	if err := d.c.do(ctx, http.MethodGet, "/v1/plans/"+planKey, nil, nil); err == nil {
		return errors.New(`this tenant already has a "pro" plan: run the demo with a new tenant's key`)
	} else if !isStatus(err, http.StatusNotFound) {
		return err
	}
	for _, m := range []map[string]any{
		{"key": "tokens", "event_type": "llm.completion", "aggregation": "sum", "value_property": "tokens"},
		{"key": "calls", "event_type": "llm.completion", "aggregation": "count"},
	} {
		if err := d.c.do(ctx, http.MethodPost, "/v1/meters", m, nil); err != nil {
			return err
		}
	}
	if err := d.c.do(ctx, http.MethodPost, "/v1/plans", map[string]any{"key": planKey, "name": "Pro"}, nil); err != nil {
		return err
	}
	var v1, v2 struct {
		Version int `json:"version"`
	}
	if err := d.c.do(ctx, http.MethodPost, "/v1/plans/"+planKey+"/versions", currentVersion, &v1); err != nil {
		return err
	}
	if err := d.c.do(ctx, http.MethodPost, fmt.Sprintf("/v1/plans/%s/versions/%d/publish", planKey, v1.Version), nil, nil); err != nil {
		return err
	}
	if err := d.c.do(ctx, http.MethodPost, "/v1/plans/"+planKey+"/versions", candidateVersion, &v2); err != nil {
		return err
	}
	d.printf("    meters tokens (sum) and calls (count)\n")
	d.printf("    plan pro: v%d published (flat $49, graduated tokens, $100 commit); v%d a draft candidate\n", v1.Version, v2.Version)

	start := res.Period.Time()
	for _, cus := range Customers {
		if err := d.c.do(ctx, http.MethodPost, "/v1/customers", map[string]any{"external_id": cus.ID, "name": cus.Name}, nil); err != nil {
			return err
		}
		sub := map[string]any{"customer_id": cus.ID, "plan": planKey, "version": v1.Version, "starts_at": start}
		if err := d.c.do(ctx, http.MethodPost, "/v1/subscriptions", sub, nil); err != nil {
			return err
		}
	}

	events := usage(res.Period)
	for i := 0; i < len(events); i += batchSize {
		batch := events[i:min(i+batchSize, len(events))]
		var out struct {
			Results []struct {
				Status string `json:"status"`
			} `json:"results"`
		}
		if err := d.c.do(ctx, http.MethodPost, "/v1/events", map[string]any{"events": batch}, &out); err != nil {
			return err
		}
		for _, r := range out.Results {
			if r.Status != "accepted" {
				return fmt.Errorf("an event came back %s", r.Status)
			}
		}
	}
	res.Events = len(events)
	d.printf("    3 customers subscribed from %s; %s events for %s\n", start.Format("2 Jan 2006"), group(strconv.Itoa(len(events))), res.Period)

	// The draft counts events up to the database clock minus the settle
	// delay; wait that out so it sees every event just sent.
	if d.opts.SettleWait > 0 {
		d.printf("    waiting %s for the events to settle\n", d.opts.SettleWait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d.opts.SettleWait):
		}
	}
	return nil
}

// usage is a deterministic month of llm.completion events: each customer
// makes up to Calls calls an hour, of about Tokens tokens each.
func usage(period ingest.Month) []map[string]any {
	rng := rand.New(rand.NewPCG(5, 7)) //nolint:gosec // demo data, not security
	var out []map[string]any
	for _, cus := range Customers {
		n := 0
		for t := period.Time(); t.Before(period.Add(1).Time()); t = t.Add(time.Hour) {
			for range rng.IntN(cus.Calls + 1) {
				n++
				out = append(out, map[string]any{
					"event_id":    fmt.Sprintf("demo-%s-%d", cus.ID, n),
					"customer_id": cus.ID,
					"event_type":  "llm.completion",
					"occurred_at": t.Add(time.Duration(rng.IntN(3600)) * time.Second).Format(time.RFC3339),
					"properties":  map[string]any{"tokens": cus.Tokens/4 + rng.IntN(cus.Tokens*2)},
				})
			}
		}
	}
	return out
}

// Invoice is the part of an invoice the demo reads.
type Invoice struct {
	ID          string `json:"id"`
	CustomerID  string `json:"customer_id"`
	Status      string `json:"status"`
	Currency    string `json:"currency"`
	TotalMinor  int64  `json:"total_minor"`
	ContentHash string `json:"content_hash"`
	CutoffAt    string `json:"cutoff_at"`
	Lines       []struct {
		ID          string  `json:"id"`
		Description string  `json:"description"`
		MeterKey    *string `json:"meter_key"`
		Quantity    string  `json:"quantity"`
		AmountMinor int64   `json:"amount_minor"`
	} `json:"lines"`
}

func (d *runner) draft(ctx context.Context, res *Result) error {
	for _, cus := range Customers {
		var inv Invoice
		if err := d.c.do(ctx, http.MethodPost, "/v1/invoices/draft", map[string]any{"customer_id": cus.ID, "period": res.Period.String()}, &inv); err != nil {
			return err
		}
		res.Drafts[cus.ID] = inv
		res.Currency = inv.Currency
		d.printf("    %-12s %12s  draft, %d lines, hash %s\n", cus.ID, d.money(inv.TotalMinor, inv.Currency), len(inv.Lines), inv.ContentHash[:12])
	}
	return nil
}

// Explain is the part of a line's explanation the demo reads.
type Explain struct {
	LineID string
	Steps  []struct {
		Name   string `json:"name"`
		Detail string `json:"detail"`
		Value  string `json:"value"`
	} `json:"steps"`
	Check *struct {
		Aggregation string `json:"aggregation"`
		Quantity    string `json:"quantity"`
		Recomputed  string `json:"recomputed"`
		Matches     bool   `json:"matches"`
	} `json:"check"`
	Events []json.RawMessage `json:"events"`
}

func (d *runner) explain(ctx context.Context, res *Result) error {
	inv := res.Drafts[focusCustomer]
	for _, l := range inv.Lines {
		if l.MeterKey == nil || *l.MeterKey != explainedMeter {
			continue
		}
		var ex Explain
		if err := d.c.do(ctx, http.MethodGet, fmt.Sprintf("/v1/invoices/%s/lines/%s/explain?limit=3", inv.ID, l.ID), nil, &ex); err != nil {
			return err
		}
		ex.LineID = l.ID
		res.Explained = ex
		d.printf("    %s's %q line, %s:\n", focusCustomer, l.Description, d.money(l.AmountMinor, inv.Currency))
		nameW, detailW := 0, 0
		for _, s := range ex.Steps {
			nameW, detailW = max(nameW, len(s.Name)), max(detailW, len(s.Detail))
		}
		for i, s := range ex.Steps {
			d.printf("      %d. %-*s  %-*s  %s\n", i+1, nameW, s.Name, detailW, s.Detail, s.Value)
		}
		if ex.Check == nil {
			return errors.New("the metered line has no check against raw events")
		}
		verdict := "matches"
		if !ex.Check.Matches {
			verdict = "DOES NOT MATCH"
		}
		d.printf("    check: billed %s, recomputed from the raw events with %s: %s, %s\n",
			group(ex.Check.Quantity), ex.Check.Aggregation, group(ex.Check.Recomputed), verdict)
		// No dashboard link here: finalizing recomputes the lines, so this
		// draft line's ID will not last. The finalize step links the final one.
		if !ex.Check.Matches {
			return errors.New("the line does not match its events")
		}
		return nil
	}
	return fmt.Errorf("%s's draft has no %s line", focusCustomer, explainedMeter)
}

// Simulation is the part of a simulation the demo reads.
type Simulation struct {
	ID                  string  `json:"id"`
	Status              string  `json:"status"`
	Version             int     `json:"version"`
	ErrorCode           *string `json:"error_code"`
	CurrentTotalMinor   *int64  `json:"current_total_minor"`
	SimulatedTotalMinor *int64  `json:"simulated_total_minor"`
	ChangeMinor         *int64  `json:"change_minor"`
	Results             []struct {
		CustomerID          string `json:"customer_id"`
		Basis               string `json:"basis"`
		CurrentTotalMinor   int64  `json:"current_total_minor"`
		SimulatedTotalMinor int64  `json:"simulated_total_minor"`
		DiffMinor           int64  `json:"diff_minor"`
	} `json:"results"`
}

func (d *runner) simulate(ctx context.Context, res *Result) error {
	var plan struct {
		Versions []struct {
			Version int    `json:"version"`
			Status  string `json:"status"`
		} `json:"versions"`
	}
	if err := d.c.do(ctx, http.MethodGet, "/v1/plans/"+planKey, nil, &plan); err != nil {
		return err
	}
	candidate := plan.Versions[len(plan.Versions)-1].Version

	var sim Simulation
	if err := d.c.do(ctx, http.MethodPost, "/v1/simulations", map[string]any{"period": res.Period.String(), "plan": planKey, "version": candidate}, &sim); err != nil {
		return err
	}
	d.printf("    queued simulation %s of pro v%d for %s; the worker runs it\n", sim.ID, candidate, res.Period)
	deadline := time.Now().Add(d.opts.Timeout)
	for sim.Status != "succeeded" {
		if sim.Status == "failed" {
			return fmt.Errorf("the simulation failed: %s", deref(sim.ErrorCode))
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the simulation is still %s after %s: is a worker running?", sim.Status, d.opts.Timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
		if err := d.c.do(ctx, http.MethodGet, "/v1/simulations/"+sim.ID, nil, &sim); err != nil {
			return err
		}
	}
	res.Simulation = sim
	cur := res.Currency
	d.printf("    %-12s %12s %12s %12s\n", "customer", "current", "pro v"+strconv.Itoa(candidate), "change")
	for _, r := range sim.Results {
		d.printf("    %-12s %12s %12s %12s\n", r.CustomerID, d.money(r.CurrentTotalMinor, cur), d.money(r.SimulatedTotalMinor, cur), d.signed(r.DiffMinor, cur))
	}
	d.printf("    %-12s %12s %12s %12s\n", "total", d.money(*sim.CurrentTotalMinor, cur), d.money(*sim.SimulatedTotalMinor, cur), d.signed(*sim.ChangeMinor, cur))
	d.printf("    nothing was billed: simulations write no invoice rows\n")
	if d.opts.DashboardURL != "" {
		d.printf("    dashboard: %s/simulations/%s\n", d.opts.DashboardURL, sim.ID)
	}
	return nil
}

func (d *runner) finalize(ctx context.Context, res *Result) error {
	draft := res.Drafts[focusCustomer]
	d.printf("    finalizing %s's draft, pinned to hash %s\n", focusCustomer, draft.ContentHash[:12])
	deadline := time.Now().Add(d.opts.Timeout)
	for {
		var inv Invoice
		err := d.c.do(ctx, http.MethodPost, "/v1/invoices/"+draft.ID+"/finalize", map[string]any{"expected_content_hash": draft.ContentHash}, &inv)
		if err == nil {
			res.Finalized = inv
			d.printf("    finalized: %s, hash %s\n", d.money(inv.TotalMinor, inv.Currency), inv.ContentHash[:12])
			d.printf("    PDF: %s/v1/invoices/%s/pdf\n", d.c.base, inv.ID)
			if d.opts.DashboardURL != "" {
				d.printf("    dashboard: %s/invoices/%s\n", d.opts.DashboardURL, inv.ID)
				for _, l := range inv.Lines {
					if l.MeterKey != nil && *l.MeterKey == explainedMeter {
						d.printf("    explained line, finalized: %s/invoices/%s/lines/%s\n", d.opts.DashboardURL, inv.ID, l.ID)
					}
				}
			}
			return nil
		}
		var apiErr *Error
		switch {
		case errors.As(err, &apiErr) && apiErr.Code == "rollups_behind":
			// Finalize checks rollups against raw events (INV-3); the
			// worker has not rolled up every event yet.
			res.FinalizeWait++
			if res.FinalizeWait == 1 {
				d.printf("    rollups are still catching up; retrying\n")
			}
		case errors.As(err, &apiErr) && apiErr.Code == "not_eligible":
			return fmt.Errorf("%s cannot be finalized until its grace period after the month ends has passed; run the demo again later in the month", res.Period)
		default:
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("rollups still behind after %s: is a worker running?", d.opts.Timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func (d *runner) money(minor int64, code string) string {
	c, ok := money.Lookup(code)
	if !ok {
		return fmt.Sprintf("%d %s", minor, code)
	}
	s := c.MinorToMajor(minor).FloatString(c.Exponent)
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	return sign + group(s) + " " + code
}

func (d *runner) signed(minor int64, code string) string {
	if minor > 0 {
		return "+" + d.money(minor, code)
	}
	return d.money(minor, code)
}

// group adds thousands separators to the integer part of a decimal string.
func group(s string) string {
	whole, frac, hasFrac := strings.Cut(s, ".")
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if hasFrac {
		b.WriteByte('.')
		b.WriteString(frac)
	}
	return b.String()
}

func deref(s *string) string {
	if s == nil {
		return "unknown"
	}
	return *s
}

// Error is an API error response.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message) }

func isStatus(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}

type client struct {
	base, key string
	http      *http.Client
}

// do sends one request and decodes a 2xx body into out. The key goes only
// in the Authorization header and is never printed (NFR-06).
func (c client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return &Error{Status: resp.StatusCode, Code: e.Error.Code, Message: e.Error.Message}
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}
