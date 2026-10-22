package outbox

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/untamedbilal/metra/internal/outbox/outboxdb"
)

// Delivery defaults (FR-WHK-03).
const (
	DefaultMaxAttempts = 15
	DefaultBatchSize   = 50
	DefaultLease       = 60 * time.Second
	DefaultTimeout     = 10 * time.Second
	maxErrorText       = 500
)

type DispatcherOptions struct {
	Client      *http.Client
	BatchSize   int
	Lease       time.Duration
	MaxAttempts int
	// Backoff is the wait before attempt n+1 after attempt n failed.
	Backoff func(attempt int) time.Duration
	Logger  *slog.Logger
}

// Dispatcher sends due webhook deliveries. Several may run at once.
type Dispatcher struct {
	pool        *pgxpool.Pool
	q           *outboxdb.Queries
	client      *http.Client
	batch       int
	lease       time.Duration
	maxAttempts int
	backoff     func(int) time.Duration
	log         *slog.Logger
}

func NewDispatcher(pool *pgxpool.Pool, opts DispatcherOptions) *Dispatcher {
	d := &Dispatcher{
		pool: pool, q: outboxdb.New(pool), client: opts.Client, batch: DefaultBatchSize,
		lease: DefaultLease, maxAttempts: DefaultMaxAttempts, backoff: DefaultBackoff, log: slog.Default(),
	}
	if d.client == nil {
		d.client = SafeClient(false, DefaultTimeout)
	}
	if opts.BatchSize > 0 {
		d.batch = opts.BatchSize
	}
	if opts.Lease > 0 {
		d.lease = opts.Lease
	}
	if opts.MaxAttempts > 0 {
		d.maxAttempts = opts.MaxAttempts
	}
	if opts.Backoff != nil {
		d.backoff = opts.Backoff
	}
	if opts.Logger != nil {
		d.log = opts.Logger
	}
	return d
}

// DefaultBackoff waits 10 s after the first failure and doubles each time,
// up to 6 h, with 20 % jitter so retries from many deliveries spread out.
func DefaultBackoff(attempt int) time.Duration {
	wait := 10 * time.Second << min(attempt-1, 11)
	wait = min(wait, 6*time.Hour)
	jitter := 0.8 + 0.4*rand.Float64() //nolint:gosec // jitter, not security
	return time.Duration(float64(wait) * jitter)
}

// RunOnce claims due deliveries and attempts each once. It returns how many
// it attempted.
func (d *Dispatcher) RunOnce(ctx context.Context) (int, error) {
	claims, err := d.q.ClaimDeliveries(ctx, outboxdb.ClaimDeliveriesParams{
		LeaseUntil: time.Now().Add(d.lease), BatchSize: int32(d.batch), //nolint:gosec // small
	})
	if err != nil {
		return 0, fmt.Errorf("claim deliveries: %w", err)
	}
	for _, c := range claims {
		d.attempt(ctx, c)
	}
	return len(claims), nil
}

// Run calls RunOnce every interval until ctx ends.
func (d *Dispatcher) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := d.RunOnce(ctx); err != nil && ctx.Err() == nil {
			d.log.ErrorContext(ctx, "webhook dispatch failed", slog.String("error", err.Error()))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *Dispatcher) attempt(ctx context.Context, c outboxdb.ClaimDeliveriesRow) {
	msg, err := d.q.GetDelivery(ctx, outboxdb.GetDeliveryParams{EndpointID: c.EndpointID, TenantID: c.TenantID, MessageID: c.MessageID})
	if err != nil {
		d.log.ErrorContext(ctx, "load delivery", slog.String("message_id", c.MessageID.String()), slog.String("error", err.Error()))
		return
	}
	status, sendErr := d.send(ctx, c, msg)
	if sendErr == nil {
		if err := d.q.MarkDelivered(ctx, outboxdb.MarkDeliveredParams{
			LastStatus: &status, TenantID: c.TenantID, MessageID: c.MessageID, EndpointID: c.EndpointID,
		}); err != nil {
			d.log.ErrorContext(ctx, "mark delivered", slog.String("error", err.Error()))
		}
		return
	}

	giveUp := int(c.Attempts) >= d.maxAttempts
	text := sendErr.Error()
	if len(text) > maxErrorText {
		text = text[:maxErrorText]
	}
	params := outboxdb.MarkAttemptFailedParams{
		NextAttemptAt: time.Now().Add(d.backoff(int(c.Attempts))), LastError: &text, GiveUp: giveUp,
		TenantID: c.TenantID, MessageID: c.MessageID, EndpointID: c.EndpointID,
	}
	if status != 0 {
		params.LastStatus = &status
	}
	if err := d.q.MarkAttemptFailed(ctx, params); err != nil {
		d.log.ErrorContext(ctx, "mark attempt failed", slog.String("error", err.Error()))
	}
	level := slog.LevelWarn
	if giveUp {
		level = slog.LevelError
	}
	d.log.Log(ctx, level, "webhook delivery failed",
		slog.String("message_id", c.MessageID.String()), slog.String("endpoint_id", c.EndpointID.String()),
		slog.Int("attempt", int(c.Attempts)), slog.Bool("gave_up", giveUp), slog.String("error", text))
}

// send POSTs the message once. A non-2xx answer is a failure with its
// status; a transport error is a failure with status 0.
func (d *Dispatcher) send(ctx context.Context, c outboxdb.ClaimDeliveriesRow, msg outboxdb.GetDeliveryRow) (int32, error) {
	body := []byte(msg.Body)
	ts := time.Now().Unix()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, msg.Url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Metra-Webhooks/1")
	req.Header.Set(HeaderMessageID, c.MessageID.String())
	req.Header.Set(HeaderEventType, msg.EventType)
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(HeaderSignature, Sign(msg.Secret, ts, body))

	resp, err := d.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	status := int32(resp.StatusCode) //nolint:gosec // HTTP status codes are small
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return status, fmt.Errorf("endpoint answered %d", resp.StatusCode)
	}
	return status, nil
}
