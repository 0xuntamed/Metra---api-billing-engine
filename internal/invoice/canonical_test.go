package invoice_test

import (
	"encoding/json"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/rating"
)

func sampleDoc() invoice.Doc {
	mid := time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC)
	v1, v2 := uuid.MustParse("00000000-0000-7000-8000-000000000001"), uuid.MustParse("00000000-0000-7000-8000-000000000002")
	c := func(n byte) *uuid.UUID {
		u := uuid.UUID{15: n}
		return &u
	}
	lineage := &invoice.Lineage{
		CustomerID: "cus_1",
		Meter:      invoice.LineageMeter{ID: uuid.UUID{15: 9}, Key: "tokens", EventType: "llm.completion", Aggregation: "sum", ValueProperty: "tokens", Filters: json.RawMessage(`{"model":["large"]}`)},
		From:       sepFrom, To: mid, CutoffAt: time.Date(2026, 10, 3, 1, 2, 3, 456789000, time.UTC),
	}
	steps := []rating.Step{{Name: "usage", Value: "10"}}
	return invoice.Doc{
		Currency: "USD", CustomerID: "cus_1", PeriodStart: sepFrom, PeriodEnd: sepTo,
		CutoffAt: lineage.CutoffAt,
		Parts:    []invoice.DocPart{{Start: sepFrom, End: mid, PlanVersionID: v1}, {Start: mid, End: sepTo, PlanVersionID: v2}},
		Lines: []invoice.Line{
			{Kind: "flat", Description: "Fee", PartStart: sepFrom, PartEnd: mid, PlanVersionID: v1, ComponentID: c(1), Quantity: d("1"), AmountMinor: 2450, Steps: steps},
			{Kind: "usage", Description: "Tokens", PartStart: sepFrom, PartEnd: mid, PlanVersionID: v1, ComponentID: c(2), MeterKey: "tokens", Quantity: d("1200.50"), AmountMinor: 300, Lineage: lineage, Steps: steps},
			{Kind: "usage", Description: "Calls", PartStart: sepFrom, PartEnd: mid, PlanVersionID: v1, ComponentID: c(3), MeterKey: "calls", Quantity: d("3"), AmountMinor: 3, Steps: steps},
			{Kind: "minimum", Description: "Minimum commit top-up", PartStart: mid, PartEnd: sepTo, PlanVersionID: v2, Quantity: d("1"), AmountMinor: 5000, Steps: steps},
			{Kind: "flat", Description: "Fee", PartStart: mid, PartEnd: sepTo, PlanVersionID: v2, ComponentID: c(4), Quantity: d("1"), AmountMinor: 2450, Steps: steps},
		},
		TotalMinor: 10203,
	}
}

// Phase 3 acceptance (CJ-4): the order lines arrive in does not change the
// canonical bytes or the hash.
func TestCanonicalIgnoresLineOrder(t *testing.T) {
	want, wantHash, err := invoice.Canonical(sampleDoc())
	require.NoError(t, err)
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a seeded shuffle for the test, not security
	for range 50 {
		doc := sampleDoc()
		rng.Shuffle(len(doc.Lines), func(i, j int) { doc.Lines[i], doc.Lines[j] = doc.Lines[j], doc.Lines[i] })
		rng.Shuffle(len(doc.Parts), func(i, j int) { doc.Parts[i], doc.Parts[j] = doc.Parts[j], doc.Parts[i] })
		got, hash, err := invoice.Canonical(doc)
		require.NoError(t, err)
		require.Equal(t, string(want), string(got))
		require.Equal(t, wantHash, hash)
	}
}

// CJ-1..3: what is in the canonical JSON, and how it is written.
func TestCanonicalContent(t *testing.T) {
	body, _, err := invoice.Canonical(sampleDoc())
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(body, &doc))

	assert.Equal(t, "USD", doc["currency"])
	assert.Equal(t, "cus_1", doc["customer_id"])
	assert.Equal(t, "2026-10-03T01:02:03.456789Z", doc["cutoff_at"], "UTC, microseconds")
	assert.Equal(t, "2026-09-01T00:00:00.000000Z", doc["period_start"])
	assert.Equal(t, float64(10203), doc["total"], "money as an integer")
	assert.Len(t, doc["parts"], 2)

	lines := doc["lines"].([]any)
	require.Len(t, lines, 5)
	first := lines[0].(map[string]any)
	assert.Equal(t, "flat", first["kind"], "CJ-4: part start, then kind")
	tokens := lines[2].(map[string]any)
	assert.Equal(t, "usage", tokens["kind"])
	assert.Equal(t, "tokens", tokens["meter_key"], "CJ-4: then meter key (calls < tokens)")
	assert.Equal(t, "1200.5", tokens["quantity"], "decimals as normalized strings")
	assert.Nil(t, tokens["prior_quantity"])
	assert.NotNil(t, tokens["lineage"])
	assert.Equal(t, "minimum", lines[4].(map[string]any)["kind"])

	for _, key := range []string{"id", "status", "created_at", "finalized_at", "content_hash"} {
		assert.NotContains(t, doc, key, "CJ-2")
	}
	assert.NotContains(t, first, "steps", "steps are not hashed (CJ-1)")
	assert.NotContains(t, first, "id")
	// Spaces inside string values ("Minimum commit top-up") are content;
	// none may appear between tokens.
	for _, ws := range []string{"\n", "\": ", ", \"", "{ ", " }"} {
		assert.NotContains(t, string(body), ws, "no insignificant whitespace")
	}
}

func TestCanonicalChangesWithContent(t *testing.T) {
	_, base, err := invoice.Canonical(sampleDoc())
	require.NoError(t, err)
	for name, mutate := range map[string]func(*invoice.Doc){
		"amount":   func(doc *invoice.Doc) { doc.Lines[0].AmountMinor++ },
		"quantity": func(doc *invoice.Doc) { doc.Lines[1].Quantity = doc.Lines[1].Quantity.Add(d("0.1")) },
		"cutoff":   func(doc *invoice.Doc) { doc.CutoffAt = doc.CutoffAt.Add(time.Microsecond) },
		"filters":  func(doc *invoice.Doc) { doc.Lines[1].Lineage.Meter.Filters = json.RawMessage(`{"model":["small"]}`) },
		"currency": func(doc *invoice.Doc) { doc.Currency = "EUR" },
	} {
		doc := sampleDoc()
		lineage := *doc.Lines[1].Lineage
		doc.Lines[1].Lineage = &lineage
		mutate(&doc)
		_, hash, err := invoice.Canonical(doc)
		require.NoError(t, err)
		assert.NotEqual(t, base, hash, name)
	}

	// Steps are presentation only: changing them does not change the hash.
	doc := sampleDoc()
	doc.Lines[0].Steps = []rating.Step{{Name: "other", Value: "1"}}
	_, hash, err := invoice.Canonical(doc)
	require.NoError(t, err)
	assert.Equal(t, base, hash)
}
