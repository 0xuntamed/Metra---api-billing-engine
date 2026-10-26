package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/outbox"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/simulate"
)

// Error codes used in the standard error shape (section 11).
const (
	codeInvalidRequest   = "invalid_request"
	codeUnauthenticated  = "unauthenticated"
	codeNotFound         = "not_found"
	codeConflict         = "conflict"
	codeMethodNotAllowed = "method_not_allowed"
	codePayloadTooLarge  = "payload_too_large"
	codeUnavailable      = "unavailable"
	codeInternal         = "internal"
)

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError writes the standard error shape:
// {"error": {"code": "...", "message": "...", "details": {}}}.
func writeError(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	writeJSON(w, status, errorBody{Error: errorDetail{Code: code, Message: message, Details: details}})
}

// writeInternal logs err and returns a generic 500 that leaks nothing.
func writeInternal(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	log.ErrorContext(r.Context(), "request failed",
		slog.String("request_id", requestIDFrom(r.Context())),
		slog.String("error", err.Error()))
	writeError(w, http.StatusInternalServerError, codeInternal, "internal error", nil)
}

// writeServiceError maps a service error to its HTTP response.
func writeServiceError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	var vErr *validate.Error
	switch {
	case errors.As(err, &vErr):
		writeError(w, http.StatusBadRequest, codeInvalidRequest, vErr.Error(), map[string]any{"field": vErr.Field})
	case errors.Is(err, auth.ErrNotFound), errors.Is(err, customer.ErrNotFound), errors.Is(err, meter.ErrNotFound), errors.Is(err, outbox.ErrNotFound),
		errors.Is(err, simulate.ErrNotFound):
		notFound(w, r)
	case errors.Is(err, plan.ErrNotFound), errors.Is(err, invoice.ErrNotFound):
		// The message names what is missing: customer, plan, or version.
		writeError(w, http.StatusNotFound, codeNotFound, err.Error(), nil)
	case invoiceConflictCode(err) != "":
		writeError(w, http.StatusConflict, invoiceConflictCode(err), err.Error(), nil)
	case errors.Is(err, invoice.ErrReconciliation):
		// The service has logged the alert (INV-3b).
		writeError(w, http.StatusInternalServerError, "reconciliation_failed", err.Error(), nil)
	case errors.Is(err, invoice.ErrLineageMismatch):
		// The service has logged the alert (FR-EXP-03).
		writeError(w, http.StatusInternalServerError, "lineage_mismatch", err.Error(), nil)
	case errors.Is(err, customer.ErrExists), errors.Is(err, meter.ErrExists), errors.Is(err, plan.ErrExists),
		errors.Is(err, plan.ErrDraft), errors.Is(err, plan.ErrOverlap), errors.Is(err, plan.ErrEnded):
		writeError(w, http.StatusConflict, codeConflict, err.Error(), nil)
	default:
		writeInternal(w, r, log, err)
	}
}

const maxBodyBytes = 1 << 20

var errBodyTooLarge = errors.New("body too large")

// decodeJSON reads exactly one JSON object of at most limit bytes into dst.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return fmt.Errorf("%w: limit is %d bytes", errBodyTooLarge, limit)
		}
		return fmt.Errorf("body must be a JSON object: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("body must hold a single JSON object")
	}
	return nil
}

// writeBodyError answers a decodeJSON failure: 413 when too large, else 400.
func writeBodyError(w http.ResponseWriter, err error) {
	if errors.Is(err, errBodyTooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, codePayloadTooLarge, err.Error(), nil)
		return
	}
	writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error(), nil)
}

// invoiceConflictCode names the invoice state conflicts, so clients can tell
// them apart without parsing messages.
func invoiceConflictCode(err error) string {
	for code, target := range map[string]error{
		"period_finalized": invoice.ErrPeriodFinalized,
		"not_eligible":     invoice.ErrNotEligible,
		"hash_mismatch":    invoice.ErrHashMismatch,
		"draft_stale":      invoice.ErrDraftStale,
		"not_finalized":    invoice.ErrNotFinalized,
		"rollups_behind":   invoice.ErrRollupsBehind,
		"has_adjustments":  invoice.ErrHasAdjustments,
	} {
		if errors.Is(err, target) {
			return code
		}
	}
	return ""
}
