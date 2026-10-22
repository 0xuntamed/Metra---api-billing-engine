package ingest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"pgregory.net/rapid"

	"github.com/untamedbilal/metra/internal/ingest"
)

// Phase 1 acceptance: random batches with random duplicates and retries
// always end with one stored event per unique event (FR-ING-03, INV-1).
func TestIngestIsIdempotentProperty(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	// From the first partitioned month up to the future limit (FR-ING-08).
	windowStart := ingest.MonthOf(now).Add(-1).Time()
	windowLen := now.Add(ingest.DefaultMaxFuture).Sub(windowStart)

	rapid.Check(t, func(rt *rapid.T) {
		tenant := newTenant(t, e.pool)

		// The universe of distinct events; batches draw from it with repeats.
		n := rapid.IntRange(1, 30).Draw(rt, "unique")
		universe := make([]json.RawMessage, n)
		reordered := make([]json.RawMessage, n)
		for i := range n {
			at := windowStart.Add(time.Duration(rapid.Int64Range(0, int64(windowLen-time.Microsecond)).Draw(rt, "at")))
			tokens := rapid.IntRange(0, 1_000_000).Draw(rt, "tokens")
			id := fmt.Sprintf("p%d", i)
			universe[i] = ev(id, at, fmt.Sprintf(`{"tokens":%d}`, tokens))
			// Same content, different layout: must count as the same event.
			reordered[i] = json.RawMessage(fmt.Sprintf(
				`{"properties":{"tokens":%d.0},"occurred_at":%q,"event_type":"llm.completion","customer_id":"cus_1","event_id":%q}`,
				tokens, at.In(time.FixedZone("", -7*3600)).Format(time.RFC3339Nano), id))
		}

		seen := map[int]bool{}
		accepted := map[int]int{}
		var last []int
		for b := range rapid.IntRange(1, 8).Draw(rt, "batches") {
			var picks []int
			if b > 0 && rapid.Bool().Draw(rt, "retry") {
				picks = last // the client retries the whole previous batch
			} else {
				picks = rapid.SliceOfN(rapid.IntRange(0, n-1), 1, 15).Draw(rt, "picks")
			}
			last = picks

			in := make([]json.RawMessage, len(picks))
			for i, p := range picks {
				in[i] = universe[p]
				if rapid.Bool().Draw(rt, "layout") {
					in[i] = reordered[p]
				}
			}
			rs, err := e.svc.Ingest(ctx, tenant, in)
			require.NoError(rt, err)
			require.Len(rt, rs, len(in))

			for i, p := range picks {
				want := ingest.StatusDuplicate
				if !seen[p] {
					want = ingest.StatusAccepted
					seen[p] = true
				}
				require.Equal(rt, want, rs[i].Status, "batch %d pos %d (event p%d)", b, i, p)
				if rs[i].Status == ingest.StatusAccepted {
					accepted[p]++
				}
			}
		}

		for p, c := range accepted {
			require.Equal(rt, 1, c, "event p%d accepted %d times", p, c)
		}
		var events, keys int
		require.NoError(rt, e.pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE tenant_id = $1`, tenant).Scan(&events))
		require.NoError(rt, e.pool.QueryRow(ctx, `SELECT count(*) FROM event_keys WHERE tenant_id = $1`, tenant).Scan(&keys))
		require.Equal(rt, len(seen), events, "stored events = unique events sent")
		require.Equal(rt, len(seen), keys, "stored keys = unique events sent")
	})
	e.assertKeysMatchEvents(t)
}
