// Package ingest validates usage events, deduplicates them, and appends them
// to the event log (FR-ING-01..11).
package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/untamedbilal/metra/internal/canonjson"
	"github.com/untamedbilal/metra/internal/ingest/ingestdb"
)

// Status is the outcome for one event of a batch (FR-ING-05).
type Status string

const (
	StatusAccepted  Status = "accepted"
	StatusDuplicate Status = "duplicate"
	StatusConflict  Status = "conflict"
	StatusInvalid   Status = "invalid"
)

// Limits from FR-ING-01 and FR-ING-09.
const (
	MaxBatchEvents = 1000
	MaxEventBytes  = 16 << 10
	MaxBatchBytes  = 5 << 20
	maxIDLength    = 255
)

// DefaultMaxFuture is how far ahead of now occurred_at may be (FR-ING-08).
const DefaultMaxFuture = 7 * 24 * time.Hour

// earliest is the lower bound for occurred_at. It keeps every accepted
// timestamp well inside what Postgres can store.
var earliest = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)

// ErrBatchSize means the batch has no events or more than MaxBatchEvents.
var ErrBatchSize = errors.New("ingest: a batch must hold 1 to 1000 events")

// Result is the outcome for one event, in the same position as the input.
type Result struct {
	EventID string
	Status  Status
	// Reason explains an invalid event.
	Reason string
}

type Options struct {
	// MaxFuture overrides DefaultMaxFuture when positive.
	MaxFuture time.Duration
	// Now overrides time.Now, for tests.
	Now func() time.Time
	// Stats, when set, counts each batch's outcomes (FR-UI-06).
	Stats *Stats
}

type Service struct {
	pool      *pgxpool.Pool
	q         *ingestdb.Queries
	maxFuture time.Duration
	now       func() time.Time
	stats     *Stats
}

func NewService(pool *pgxpool.Pool, opts Options) *Service {
	s := &Service{pool: pool, q: ingestdb.New(pool), maxFuture: DefaultMaxFuture, now: time.Now, stats: opts.Stats}
	if opts.MaxFuture > 0 {
		s.maxFuture = opts.MaxFuture
	}
	if opts.Now != nil {
		s.now = opts.Now
	}
	return s
}

// event is a validated event, ready to store.
type event struct {
	eventID    string
	customerID string
	eventType  string
	occurredAt time.Time
	properties []byte // canonical JSON object
	hash       []byte // SHA-256 of the canonical payload (FR-ING-04)
}

// Ingest validates a batch and appends its new events in one transaction.
// It returns one result per input event, in input order. An invalid event
// never fails the batch (FR-ING-05). The transaction commits before Ingest
// returns, so an accepted event is durable (NFR-04).
func (s *Service) Ingest(ctx context.Context, tenantID uuid.UUID, raw []json.RawMessage) ([]Result, error) {
	if len(raw) == 0 || len(raw) > MaxBatchEvents {
		return nil, ErrBatchSize
	}

	now := s.now()
	results := make([]Result, len(raw))
	events := make([]event, len(raw))
	firstOf := map[string]int{} // event_id -> index of its first valid copy
	for i, r := range raw {
		ev, err := s.parse(r, now)
		results[i].EventID = ev.eventID
		if err != nil {
			results[i].Status, results[i].Reason = StatusInvalid, err.Error()
			continue
		}
		events[i] = ev
		if _, ok := firstOf[ev.eventID]; !ok {
			firstOf[ev.eventID] = i
		}
	}
	if len(firstOf) == 0 {
		s.count(tenantID, now, results, events)
		return results, nil
	}

	inserted, stored, err := s.store(ctx, tenantID, events, firstOf)
	if err != nil {
		return nil, err
	}

	// Every copy is judged against the payload stored under its key: the
	// copy that was inserted is accepted, the rest are duplicates or
	// conflicts (FR-ING-03, FR-ING-04).
	for i := range results {
		if results[i].Status == StatusInvalid {
			continue
		}
		id := events[i].eventID
		switch {
		case inserted[id] && firstOf[id] == i:
			results[i].Status = StatusAccepted
		case bytes.Equal(events[i].hash, stored[id]):
			results[i].Status = StatusDuplicate
		default:
			results[i].Status = StatusConflict
		}
	}
	s.count(tenantID, now, results, events)
	return results, nil
}

// count records a committed batch's outcomes, if stats are kept. An
// accepted event is late when its month had ended at ingest (TL-5).
func (s *Service) count(tenantID uuid.UUID, now time.Time, results []Result, events []event) {
	if s.stats == nil {
		return
	}
	month := MonthOf(now).Time()
	late := 0
	for i, r := range results {
		if r.Status == StatusAccepted && events[i].occurredAt.Before(month) {
			late++
		}
	}
	s.stats.record(tenantID, now, results, late)
}

// store claims dedup keys for the first copy of each event_id and appends
// the events whose key it claimed. It returns which keys it inserted and the
// stored payload hash of every key.
func (s *Service) store(ctx context.Context, tenantID uuid.UUID, events []event, firstOf map[string]int) (
	inserted map[string]bool, stored map[string][]byte, err error,
) {
	// Sorted keys give every transaction the same lock order, so overlapping
	// batches cannot deadlock.
	ids := make([]string, 0, len(firstOf))
	for id := range firstOf {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	keys := ingestdb.InsertEventKeysParams{TenantID: tenantID}
	uuids := make(map[string]uuid.UUID, len(ids))
	for _, id := range ids {
		ev := events[firstOf[id]]
		u, err := uuid.NewV7()
		if err != nil {
			return nil, nil, err
		}
		uuids[id] = u
		keys.EventIds = append(keys.EventIds, id)
		keys.EventUuids = append(keys.EventUuids, u)
		keys.OccurredAts = append(keys.OccurredAts, ev.occurredAt)
		keys.PayloadHashes = append(keys.PayloadHashes, ev.hash)
	}

	inserted = make(map[string]bool, len(ids))
	stored = make(map[string][]byte, len(ids))
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		newIDs, err := q.InsertEventKeys(ctx, keys)
		if err != nil {
			return fmt.Errorf("insert event keys: %w", err)
		}
		for _, id := range newIDs {
			inserted[id] = true
			stored[id] = events[firstOf[id]].hash
		}

		var existing []string
		rows := ingestdb.InsertEventsParams{TenantID: tenantID}
		for _, id := range ids {
			if !inserted[id] {
				existing = append(existing, id)
				continue
			}
			ev := events[firstOf[id]]
			rows.Ids = append(rows.Ids, uuids[id])
			rows.EventIds = append(rows.EventIds, id)
			rows.CustomerExternalIds = append(rows.CustomerExternalIds, ev.customerID)
			rows.EventTypes = append(rows.EventTypes, ev.eventType)
			rows.OccurredAts = append(rows.OccurredAts, ev.occurredAt)
			rows.Properties = append(rows.Properties, string(ev.properties))
			rows.PayloadHashes = append(rows.PayloadHashes, ev.hash)
		}

		if len(existing) > 0 {
			hashes, err := q.GetEventKeyHashes(ctx, ingestdb.GetEventKeyHashesParams{TenantID: tenantID, EventIds: existing})
			if err != nil {
				return fmt.Errorf("read event keys: %w", err)
			}
			for _, h := range hashes {
				stored[h.EventID] = h.PayloadHash
			}
			if len(hashes) != len(existing) {
				// ON CONFLICT waits for the other transaction to commit, so
				// a key that was not inserted must be visible now.
				return fmt.Errorf("event keys vanished: want %d, read %d", len(existing), len(hashes))
			}
		}

		if len(rows.Ids) > 0 {
			if err := q.InsertEvents(ctx, rows); err != nil {
				return fmt.Errorf("insert events: %w", err)
			}
			// Same transaction: a late event and its mark commit together
			// (section 9.3), so no late event can go unadjusted.
			if err := q.MarkLatePeriods(ctx, ingestdb.MarkLatePeriodsParams{
				TenantID: tenantID, CustomerExternalIds: rows.CustomerExternalIds, OccurredAts: rows.OccurredAts,
			}); err != nil {
				return fmt.Errorf("mark late periods: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("ingest: %w", err)
	}
	return inserted, stored, nil
}

type input struct {
	EventID    *string         `json:"event_id"`
	CustomerID *string         `json:"customer_id"`
	EventType  *string         `json:"event_type"`
	OccurredAt *string         `json:"occurred_at"`
	Properties json.RawMessage `json:"properties"`
}

// parse validates one event (FR-ING-02, 08, 09). On error the returned event
// still carries the event_id when it could be read, for the result.
func (s *Service) parse(raw json.RawMessage, now time.Time) (event, error) {
	var ev event
	if len(raw) > MaxEventBytes {
		return ev, fmt.Errorf("event exceeds 16 KB")
	}
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' {
		return ev, errors.New("event must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var in input
	if err := dec.Decode(&in); err != nil {
		return ev, fmt.Errorf("event is not valid: %s", strings.TrimPrefix(err.Error(), "json: "))
	}

	var err error
	if ev.eventID, err = requireID("event_id", in.EventID); err != nil {
		ev.eventID = ""
		return ev, err
	}
	if ev.customerID, err = requireID("customer_id", in.CustomerID); err != nil {
		return ev, err
	}
	if ev.eventType, err = requireID("event_type", in.EventType); err != nil {
		return ev, err
	}

	if in.OccurredAt == nil {
		return ev, errors.New("occurred_at is required")
	}
	at, err := time.Parse(time.RFC3339Nano, *in.OccurredAt)
	if err != nil {
		return ev, errors.New("occurred_at must be an RFC 3339 timestamp with a time zone")
	}
	ev.occurredAt = at.UTC().Truncate(time.Microsecond)
	if ev.occurredAt.Before(earliest) {
		return ev, errors.New("occurred_at is before 1970")
	}
	if ev.occurredAt.After(now.Add(s.maxFuture)) {
		return ev, fmt.Errorf("occurred_at is more than %s in the future", s.maxFuture)
	}

	props := map[string]any{}
	if len(in.Properties) > 0 && !bytes.Equal(bytes.TrimSpace(in.Properties), []byte("null")) {
		v, err := canonjson.Parse(in.Properties)
		if err != nil {
			return ev, fmt.Errorf("properties: %s", strings.TrimPrefix(err.Error(), "canonjson: "))
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return ev, errors.New("properties must be a JSON object")
		}
		props = obj
	}
	if ev.properties, err = canonjson.Marshal(props); err != nil {
		return ev, fmt.Errorf("properties: %s", strings.TrimPrefix(err.Error(), "canonjson: "))
	}

	// The hash covers what the event says, not its key (FR-ING-04, ADR-0003).
	payload, err := canonjson.Marshal(map[string]any{
		"customer_id": ev.customerID,
		"event_type":  ev.eventType,
		"occurred_at": canonjson.FormatTime(ev.occurredAt),
		"properties":  props,
	})
	if err != nil {
		return ev, err
	}
	sum := sha256.Sum256(payload)
	ev.hash = sum[:]
	return ev, nil
}

func requireID(field string, v *string) (string, error) {
	if v == nil || *v == "" {
		return "", fmt.Errorf("%s is required", field)
	}
	if utf8.RuneCountInString(*v) > maxIDLength {
		return "", fmt.Errorf("%s must be at most %d characters", field, maxIDLength)
	}
	if strings.IndexFunc(*v, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%s must not contain control characters", field)
	}
	return *v, nil
}
