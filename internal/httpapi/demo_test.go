package httpapi

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/demo"
	"github.com/untamedbilal/metra/internal/ingest"
)

// The docs/demo.md script end to end (Phase 5 acceptance): seed data, draft,
// explain a line, simulate a new plan, finalize. Workers run in the
// background, as in the Compose stack.
func TestDemoRunsEndToEnd(t *testing.T) {
	now := time.Now().UTC()
	if now.Sub(ingest.MonthOf(now).Time()) < 25*time.Hour {
		t.Skip("last month is not past its finalize grace period yet")
	}
	a := newAPI(t)
	ctx := t.Context()
	_, key, err := a.svc.CreateTenant(ctx, "Demo", "USD")
	require.NoError(t, err)

	go a.agg.Run(ctx, 20*time.Millisecond)
	go a.sims.Run(ctx, 20*time.Millisecond)

	var out bytes.Buffer
	opts := demo.Options{BaseURL: a.srv.URL, APIKey: key.Plain, Now: now, Timeout: time.Minute, Out: &out}
	res, err := demo.Run(ctx, opts)
	require.NoError(t, err, out.String())

	assert.Positive(t, res.Events)
	require.Len(t, res.Drafts, len(demo.Customers))
	require.NotNil(t, res.Explained.Check)
	assert.True(t, res.Explained.Check.Matches)
	assert.NotEmpty(t, res.Explained.Steps)

	// The simulator's current totals are the drafts' totals.
	sim := res.Simulation
	require.Equal(t, "succeeded", sim.Status)
	require.Len(t, sim.Results, len(demo.Customers))
	var current int64
	for _, r := range sim.Results {
		assert.Equal(t, res.Drafts[r.CustomerID].TotalMinor, r.CurrentTotalMinor, r.CustomerID)
		current += r.CurrentTotalMinor
	}
	assert.Equal(t, current, *sim.CurrentTotalMinor)
	assert.NotZero(t, *sim.ChangeMinor, "the candidate prices differently")

	draft := res.Drafts["cus_acme"]
	assert.Equal(t, "finalized", res.Finalized.Status)
	assert.Equal(t, draft.TotalMinor, res.Finalized.TotalMinor)
	assert.Equal(t, draft.ContentHash, res.Finalized.ContentHash, "finalized exactly the reviewed draft")

	assert.NotContains(t, out.String(), key.Plain, "NFR-06")
	for _, want := range []string{"1/5 Seed", "2/5 Draft", "3/5 Explain", "4/5 Simulate", "5/5 Finalize", "finalized:", "Done."} {
		assert.Contains(t, out.String(), want)
	}

	// A second run refuses to mix its data with the first.
	_, err = demo.Run(ctx, opts)
	assert.ErrorContains(t, err, "new tenant")
}
