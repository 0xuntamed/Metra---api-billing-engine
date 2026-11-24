package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/rating"
)

// benchPlan is the plan the draft benchmark bills the measured customer
// with. Version 1, the subscribed one, is a typical LLM plan: a fee, a
// graduated token price and a per-call price. Version 2 prices every
// benchmark meter, so pricing under it is the most work a draft can be
// asked to do over these events.
const benchPlan = "bench"

func runDraft(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("draft", flag.ContinueOnError)
	f := newSeedFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	pool, tenantID, err := openSeeded(ctx, f)
	if err != nil {
		return err
	}
	defer pool.Close()
	if _, err := ensureMeters(ctx, meter.NewService(pool), tenantID); err != nil {
		return err
	}
	plans := plan.NewService(pool)
	allMeters, err := ensureBenchPlan(ctx, plans, customer.NewService(pool), tenantID)
	if err != nil {
		return err
	}

	// The draft settles nothing: all the events are a month old, so the
	// cutoff only has to be after them.
	invoices := invoice.NewService(pool, invoice.Options{})
	period := ingest.MonthOf(benchMonth)
	cutoff := time.Now()
	started := time.Now()

	var results []draftResult
	for _, c := range []struct {
		name string
		run  func() (int, error)
	}{
		{"draft, typical plan (fee, sum, count): computes, stores and hashes the invoice", func() (int, error) {
			inv, err := invoices.Draft(ctx, tenantID, benchCustomer, period, &cutoff)
			return len(inv.Lines), err
		}},
		{"price under every meter (count, sum, max, unique_count, filtered): computes only", func() (int, error) {
			priced, err := invoices.Price(ctx, tenantID, benchCustomer, period, cutoff, &allMeters)
			if err != nil {
				return 0, err
			}
			return len(priced[0].Lines), nil
		}},
	} {
		var times []time.Duration
		lines := 0
		for range *f.runs {
			t0 := time.Now()
			if lines, err = c.run(); err != nil {
				return fmt.Errorf("%s: %w", c.name, err)
			}
			times = append(times, time.Since(t0))
		}
		slices.Sort(times)
		fmt.Printf("%-82s lines=%d min=%s median=%s\n", c.name, lines, times[0].Round(time.Millisecond), times[len(times)/2].Round(time.Millisecond))
		results = append(results, draftResult{Case: c.name, Lines: lines, MinMS: msOf(times[0]), MedianMS: msOf(times[len(times)/2])})
	}
	return writeReport(*f.jsonOut, "draft", started, f.params(), results)
}

type draftResult struct {
	Case     string  `json:"case"`
	Lines    int     `json:"lines"`
	MinMS    float64 `json:"min_ms"`
	MedianMS float64 `json:"median_ms"`
}

// ensureBenchPlan creates the measured customer, the bench plan and the
// subscription to version 1 from the start of the bench month, or finds
// them from an earlier run. It returns version 2.
func ensureBenchPlan(ctx context.Context, plans *plan.Service, customers *customer.Service, tenantID uuid.UUID) (plan.Version, error) {
	if _, err := customers.Create(ctx, tenantID, benchCustomer, "Benchmark customer"); err != nil && !errors.Is(err, customer.ErrExists) {
		return plan.Version{}, err
	}
	_, err := plans.CreatePlan(ctx, tenantID, benchPlan, "Benchmark")
	switch {
	case errors.Is(err, plan.ErrExists):
		return plans.GetVersion(ctx, tenantID, benchPlan, 2)
	case err != nil:
		return plan.Version{}, err
	}

	d := decimal.RequireFromString
	upTo := d("1000000")
	typical := []rating.Component{
		{ID: "fee", Name: "Platform fee", Model: rating.Flat, Amount: d("49")},
		{ID: "tokens", Name: "Tokens", MeterKey: "tokens", Model: rating.Graduated, Included: d("100000"),
			Tiers: []rating.Tier{{UpTo: &upTo, UnitPrice: d("0.0002")}, {UnitPrice: d("0.0001")}}},
		{ID: "calls", Name: "API calls", MeterKey: "calls", Model: rating.PerUnit, UnitPrice: d("0.002")},
	}
	every := []rating.Component{{ID: "fee", Name: "Platform fee", Model: rating.Flat, Amount: d("49")}}
	for _, m := range benchMeters {
		every = append(every, rating.Component{ID: m.Key, Name: m.Key, MeterKey: m.Key, Model: rating.PerUnit, UnitPrice: d("0.001")})
	}

	if _, err := plans.CreateVersion(ctx, tenantID, benchPlan, plan.VersionInput{Components: typical}); err != nil {
		return plan.Version{}, err
	}
	if _, err := plans.Publish(ctx, tenantID, benchPlan, 1); err != nil {
		return plan.Version{}, err
	}
	all, err := plans.CreateVersion(ctx, tenantID, benchPlan, plan.VersionInput{Components: every})
	if err != nil {
		return plan.Version{}, err
	}
	_, err = plans.Subscribe(ctx, tenantID, plan.SubscribeInput{
		CustomerExternalID: benchCustomer, PlanKey: benchPlan, Version: 1, StartsAt: benchMonth,
	})
	if err != nil {
		return plan.Version{}, err
	}
	return all, nil
}
