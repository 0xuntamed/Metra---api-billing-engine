// Package outbox delivers webhooks through a transactional outbox
// (FR-WHK-01..04, ADR-0010). A message is written in the same transaction
// as the state change it reports, a dispatcher sends it at least once with
// exponential backoff, and every request is signed with HMAC-SHA256.
package outbox

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/untamedbilal/metra/internal/outbox/outboxdb"
)

// Event types (FR-WHK-01).
const (
	EventInvoiceFinalized = "invoice.finalized"
	EventInvoiceVoided    = "invoice.voided"
	EventThresholdReached = "threshold.reached"
)

// EventTypes lists every event an endpoint can subscribe to.
var EventTypes = []string{EventInvoiceFinalized, EventInvoiceVoided, EventThresholdReached}

// Request headers. Receivers deduplicate by message ID (FR-WHK-03) and
// check the signature (FR-WHK-04).
const (
	HeaderMessageID = "Metra-Message-Id"
	HeaderEventType = "Metra-Event-Type"
	HeaderTimestamp = "Metra-Timestamp"
	HeaderSignature = "Metra-Signature"
)

// Enqueue writes a message and one delivery per subscribed endpoint inside
// the caller's transaction (FR-WHK-02): if the state change rolls back, so
// does the message. It returns the message ID.
func Enqueue(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, eventType string, data any) (uuid.UUID, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, err
	}
	body, err := json.Marshal(struct {
		ID        uuid.UUID `json:"id"`
		Type      string    `json:"type"`
		CreatedAt time.Time `json:"created_at"`
		Data      any       `json:"data"`
	}{ID: id, Type: eventType, CreatedAt: time.Now().UTC().Truncate(time.Microsecond), Data: data})
	if err != nil {
		return uuid.Nil, err
	}
	q := outboxdb.New(tx)
	if err := q.InsertMessage(ctx, outboxdb.InsertMessageParams{ID: id, TenantID: tenantID, EventType: eventType, Body: string(body)}); err != nil {
		return uuid.Nil, fmt.Errorf("insert outbox message: %w", err)
	}
	if _, err := q.FanOut(ctx, outboxdb.FanOutParams{MessageID: id, TenantID: tenantID, EventType: eventType}); err != nil {
		return uuid.Nil, fmt.Errorf("fan out deliveries: %w", err)
	}
	return id, nil
}

// Sign returns the Metra-Signature header value for a request:
// "v1=" + hex(HMAC-SHA256(secret, timestamp + "." + body)). The timestamp
// in the signed content stops replays of old requests.
func Sign(secret string, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(timestamp, 10) + "."))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

// Verify checks a request the way a receiver should: the signature
// matches, in constant time, and the timestamp is within tolerance of now.
func Verify(secret, timestampHeader, signatureHeader string, body []byte, now time.Time, tolerance time.Duration) bool {
	ts, err := strconv.ParseInt(timestampHeader, 10, 64)
	if err != nil {
		return false
	}
	if d := now.Sub(time.Unix(ts, 0)); d > tolerance || d < -tolerance {
		return false
	}
	return hmac.Equal([]byte(Sign(secret, ts, body)), []byte(signatureHeader))
}
