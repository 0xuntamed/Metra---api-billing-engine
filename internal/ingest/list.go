package ingest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/canonjson"
	"github.com/untamedbilal/metra/internal/ingest/ingestdb"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

const (
	DefaultPageSize = 100
	MaxPageSize     = 1000
)

// ListParams selects one customer's events with occurred_at in [From, To).
type ListParams struct {
	CustomerExternalID string
	From, To           time.Time
	Limit              int
	// Cursor is the NextCursor of the previous page, or empty.
	Cursor string
}

// StoredEvent is an event as stored in the log.
type StoredEvent struct {
	ID                 uuid.UUID
	EventID            string
	CustomerExternalID string
	EventType          string
	OccurredAt         time.Time
	IngestedAt         time.Time
	Properties         json.RawMessage
}

type Page struct {
	Events []StoredEvent
	// NextCursor is empty on the last page.
	NextCursor string
}

// List returns one page of events in (occurred_at, id) order.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, p ListParams) (Page, error) {
	if err := validate.Text("customer_id", p.CustomerExternalID, maxIDLength); err != nil {
		return Page{}, err
	}
	if !p.From.Before(p.To) {
		return Page{}, validate.Errorf("from", "must be before to")
	}
	if p.Limit == 0 {
		p.Limit = DefaultPageSize
	}
	if p.Limit < 1 || p.Limit > MaxPageSize {
		return Page{}, validate.Errorf("limit", "must be 1 to %d", MaxPageSize)
	}
	afterAt, afterID := p.From, uuid.Nil
	if p.Cursor != "" {
		var err error
		if afterAt, afterID, err = decodeCursor(p.Cursor); err != nil {
			return Page{}, validate.Errorf("cursor", "is not valid")
		}
	}

	rows, err := s.q.ListEvents(ctx, ingestdb.ListEventsParams{
		TenantID:           tenantID,
		CustomerExternalID: p.CustomerExternalID,
		FromTime:           p.From,
		ToTime:             p.To,
		AfterOccurredAt:    afterAt,
		AfterID:            afterID,
		PageLimit:          int32(p.Limit + 1), //nolint:gosec // Limit is at most MaxPageSize
	})
	if err != nil {
		return Page{}, fmt.Errorf("list events: %w", err)
	}

	var page Page
	if len(rows) > p.Limit {
		rows = rows[:p.Limit]
		last := rows[len(rows)-1]
		page.NextCursor = encodeCursor(last.OccurredAt, last.ID)
	}
	page.Events = make([]StoredEvent, len(rows))
	for i, r := range rows {
		page.Events[i] = StoredEvent{
			ID:                 r.ID,
			EventID:            r.EventID,
			CustomerExternalID: r.CustomerExternalID,
			EventType:          r.EventType,
			OccurredAt:         r.OccurredAt,
			IngestedAt:         r.IngestedAt,
			Properties:         json.RawMessage(r.Properties),
		}
	}
	return page, nil
}

// A cursor is the position of the last row of a page. It is opaque to
// clients: base64url of "<canonical time>|<uuid>".
func encodeCursor(at time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(canonjson.FormatTime(at) + "|" + id.String()))
}

func decodeCursor(s string) (time.Time, uuid.UUID, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	at, id, ok := strings.Cut(string(b), "|")
	if !ok {
		return time.Time{}, uuid.Nil, fmt.Errorf("cursor: missing separator")
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	u, err := uuid.Parse(id)
	return t, u, err
}
