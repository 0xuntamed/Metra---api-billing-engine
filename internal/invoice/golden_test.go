package invoice_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/canonjson"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/rating"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

// Golden-file tests (Phase 3 acceptance). Each testdata/scenarios/*.json
// sets up meters, plans, subscriptions, and events; the runner drafts the
// customer's invoice and compares its canonical JSON with
// testdata/golden/*.json. Every scenario also states its total, worked out
// by hand, so a golden file can never just bless whatever the code did.
//
// Regenerate after an intended change: go test ./internal/invoice -run Golden -update

var update = flag.Bool("update", false, "rewrite the golden files")

type scenario struct {
	Description   string            `json:"description"`
	Currency      string            `json:"currency"`
	Period        string            `json:"period"`
	ExpectTotal   int64             `json:"expect_total"`
	Meters        []meterSpec       `json:"meters"`
	Plans         []planSpec        `json:"plans"`
	Subscriptions []subSpec         `json:"subscriptions"`
	Events        []eventSpec       `json:"events"`
	LateEvents    []eventSpec       `json:"late_events"`
	Notes         map[string]string `json:"notes"`
}

type meterSpec struct {
	Key           string          `json:"key"`
	EventType     string          `json:"event_type"`
	Aggregation   string          `json:"aggregation"`
	ValueProperty string          `json:"value_property"`
	Filters       json.RawMessage `json:"filters"`
}

type planSpec struct {
	Key      string        `json:"key"`
	Versions []versionSpec `json:"versions"`
}

type versionSpec struct {
	MinimumCommit *decimal.Decimal `json:"minimum_commit"`
	Components    []struct {
		Name      string           `json:"name"`
		Model     string           `json:"model"`
		Meter     string           `json:"meter"`
		Amount    *decimal.Decimal `json:"amount"`
		UnitPrice *decimal.Decimal `json:"unit_price"`
		Included  *decimal.Decimal `json:"included"`
		Tiers     []struct {
			UpTo      *decimal.Decimal `json:"up_to"`
			UnitPrice decimal.Decimal  `json:"unit_price"`
		} `json:"tiers"`
	} `json:"components"`
}

type subSpec struct {
	Plan     string     `json:"plan"`
	Version  int        `json:"version"`
	StartsAt time.Time  `json:"starts_at"`
	EndsAt   *time.Time `json:"ends_at"`
}

type eventSpec struct {
	CustomerID string          `json:"customer_id"`
	EventType  string          `json:"event_type"`
	OccurredAt time.Time       `json:"occurred_at"`
	Properties json.RawMessage `json:"properties"`
	Repeat     int             `json:"repeat"`
}

func TestGolden(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "scenarios", "*.json"))
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(files), 10, "Phase 3 needs at least 10 golden scenarios")

	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".json")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(file) //nolint:gosec // test data path
			require.NoError(t, err)
			var sc scenario
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			require.NoError(t, dec.Decode(&sc))

			inv, body := runScenario(t, sc)
			assert.Equal(t, sc.ExpectTotal, inv.TotalMinor, "hand-computed total: %s", sc.Description)

			got := normalize(t, body, inv.CutoffAt)
			goldenPath := filepath.Join("testdata", "golden", name+".json")
			if *update {
				require.NoError(t, os.WriteFile(goldenPath, got, 0o600))
				return
			}
			want, err := os.ReadFile(goldenPath) //nolint:gosec // test data path
			require.NoError(t, err, "missing golden file: run with -update")
			assert.Equal(t, string(want), string(got), "canonical invoice differs from %s", goldenPath)
		})
	}
}

func runScenario(t *testing.T, sc scenario) (invoice.Invoice, []byte) {
	t.Helper()
	pool := pgtest.NewDB(t)
	_, err := ingest.EnsurePartitions(ctx, pool, mustMonth("2026-08"), mustMonth("2026-12"))
	require.NoError(t, err)
	tn, _, err := auth.NewService(pool).CreateTenant(ctx, "Golden", sc.Currency)
	require.NoError(t, err)
	_, err = customer.NewService(pool).Create(ctx, tn.ID, "cus_1", "")
	require.NoError(t, err)

	meters := meter.NewService(pool)
	for _, m := range sc.Meters {
		_, err := meters.Create(ctx, tn.ID, meter.Definition{
			Key: m.Key, EventType: m.EventType, Aggregation: meter.Aggregation(m.Aggregation),
			ValueProperty: m.ValueProperty, Filters: m.Filters,
		})
		require.NoError(t, err, m.Key)
	}

	plans := plan.NewService(pool)
	for _, p := range sc.Plans {
		_, err := plans.CreatePlan(ctx, tn.ID, p.Key, p.Key)
		require.NoError(t, err)
		for i, v := range p.Versions {
			in := plan.VersionInput{MinimumCommit: v.MinimumCommit}
			for _, c := range v.Components {
				rc := rating.Component{Name: c.Name, Model: rating.Model(c.Model), MeterKey: c.Meter}
				for dst, src := range map[*decimal.Decimal]*decimal.Decimal{&rc.Amount: c.Amount, &rc.UnitPrice: c.UnitPrice, &rc.Included: c.Included} {
					if src != nil {
						*dst = *src
					}
				}
				for _, tr := range c.Tiers {
					rc.Tiers = append(rc.Tiers, rating.Tier{UpTo: tr.UpTo, UnitPrice: tr.UnitPrice})
				}
				in.Components = append(in.Components, rc)
			}
			_, err := plans.CreateVersion(ctx, tn.ID, p.Key, in)
			require.NoError(t, err)
			_, err = plans.Publish(ctx, tn.ID, p.Key, i+1)
			require.NoError(t, err)
		}
	}
	for _, s := range sc.Subscriptions {
		_, err := plans.Subscribe(ctx, tn.ID, plan.SubscribeInput{
			CustomerExternalID: "cus_1", PlanKey: s.Plan, Version: s.Version, StartsAt: s.StartsAt, EndsAt: s.EndsAt,
		})
		require.NoError(t, err)
	}

	ing := ingest.NewService(pool, ingest.Options{})
	seq := 0
	send := func(events []eventSpec) {
		var raw []json.RawMessage
		for _, ev := range events {
			for range max(ev.Repeat, 1) {
				seq++
				cust := ev.CustomerID
				if cust == "" {
					cust = "cus_1"
				}
				evType := ev.EventType
				if evType == "" {
					evType = "llm.completion"
				}
				b, err := json.Marshal(map[string]any{
					"event_id": fmt.Sprintf("ev%05d", seq), "customer_id": cust, "event_type": evType,
					"occurred_at": ev.OccurredAt, "properties": ev.Properties,
				})
				require.NoError(t, err)
				raw = append(raw, b)
			}
		}
		for len(raw) > 0 {
			n := min(len(raw), ingest.MaxBatchEvents)
			rs, err := ing.Ingest(ctx, tn.ID, raw[:n])
			require.NoError(t, err)
			for _, r := range rs {
				require.Equal(t, ingest.StatusAccepted, r.Status, r.Reason)
			}
			raw = raw[n:]
		}
	}
	send(sc.Events)
	var cutoff time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&cutoff))
	send(sc.LateEvents) // ingested after the cutoff: never in this invoice

	svc := invoice.NewService(pool, invoice.Options{})
	inv, err := svc.Draft(ctx, tn.ID, "cus_1", mustMonth(sc.Period), &cutoff)
	require.NoError(t, err)
	require.NoError(t, svc.Verify(ctx, tn.ID, inv.ID))
	body, err := svc.Canonical(ctx, tn.ID, inv.ID)
	require.NoError(t, err)
	return inv, body
}

var uuidRe = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// normalize makes a canonical invoice comparable across runs: generated
// UUIDs become <id-N> in order of first appearance, and the run's cutoff
// becomes <cutoff>. The result is indented for review.
func normalize(t *testing.T, body []byte, cutoff time.Time) []byte {
	t.Helper()
	s := strings.ReplaceAll(string(body), canonjson.FormatTime(cutoff), "<cutoff>")
	ids := map[string]string{}
	s = uuidRe.ReplaceAllStringFunc(s, func(id string) string {
		if _, ok := ids[id]; !ok {
			ids[id] = fmt.Sprintf("<id-%d>", len(ids)+1)
		}
		return ids[id]
	})
	var out bytes.Buffer
	require.NoError(t, json.Indent(&out, []byte(s), "", "  "))
	out.WriteByte('\n')
	return out.Bytes()
}
