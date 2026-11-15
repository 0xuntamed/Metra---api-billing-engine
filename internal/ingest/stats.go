package ingest

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/untamedbilal/metra/internal/ingest/ingestdb"
)

// Stats counts ingest outcomes per tenant and minute for the health view
// (FR-UI-06). Counts are kept in memory and added to ingest_stats by Flush,
// so an ingest transaction never waits on a row other ingests also write
// (NFR-01, ADR-0012). A crash loses the counts since the last flush: these
// are health numbers, not billing data.
type Stats struct {
	q       *ingestdb.Queries
	mu      sync.Mutex
	pending map[statsKey]*statsCounts
}

type statsKey struct {
	tenant uuid.UUID
	minute time.Time
}

type statsCounts struct{ accepted, duplicate, conflict, invalid, late int64 }

func NewStats(pool *pgxpool.Pool) *Stats {
	return &Stats{q: ingestdb.New(pool), pending: map[statsKey]*statsCounts{}}
}

// record counts one batch's results, ingested at now. late counts the
// accepted events whose month had ended.
func (s *Stats) record(tenantID uuid.UUID, now time.Time, results []Result, late int) {
	var c statsCounts
	for _, r := range results {
		switch r.Status {
		case StatusAccepted:
			c.accepted++
		case StatusDuplicate:
			c.duplicate++
		case StatusConflict:
			c.conflict++
		case StatusInvalid:
			c.invalid++
		}
	}
	c.late = int64(late)

	s.mu.Lock()
	defer s.mu.Unlock()
	k := statsKey{tenantID, now.UTC().Truncate(time.Minute)}
	p, ok := s.pending[k]
	if !ok {
		p = &statsCounts{}
		s.pending[k] = p
	}
	p.add(c)
}

func (c *statsCounts) add(o statsCounts) {
	c.accepted += o.accepted
	c.duplicate += o.duplicate
	c.conflict += o.conflict
	c.invalid += o.invalid
	c.late += o.late
}

// Flush adds the counts since the last flush to ingest_stats, in one
// statement. On failure the counts are kept for the next flush.
func (s *Stats) Flush(ctx context.Context) error {
	s.mu.Lock()
	batch := s.pending
	s.pending = map[statsKey]*statsCounts{}
	s.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}

	var p ingestdb.AddIngestStatsParams
	for k, c := range batch {
		p.TenantIds = append(p.TenantIds, k.tenant)
		p.Minutes = append(p.Minutes, k.minute)
		p.Accepted = append(p.Accepted, c.accepted)
		p.Duplicate = append(p.Duplicate, c.duplicate)
		p.Conflict = append(p.Conflict, c.conflict)
		p.Invalid = append(p.Invalid, c.invalid)
		p.Late = append(p.Late, c.late)
	}
	if err := s.q.AddIngestStats(ctx, p); err != nil {
		s.mu.Lock()
		for k, c := range batch {
			if mine, ok := s.pending[k]; ok {
				mine.add(*c)
			} else {
				s.pending[k] = c
			}
		}
		s.mu.Unlock()
		return fmt.Errorf("flush ingest stats: %w", err)
	}
	return nil
}

// Run flushes every interval until ctx ends. The caller flushes once more
// after the last request is served.
func (s *Stats) Run(ctx context.Context, log *slog.Logger, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := s.Flush(ctx); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "ingest stats not flushed; kept for the next try", slog.String("error", err.Error()))
		}
	}
}
