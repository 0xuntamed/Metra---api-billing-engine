// Package canonjson encodes JSON in one canonical form, so equal content
// always gives equal bytes. It is pure: no I/O, no clock.
//
// The rules (CJ-3, FR-ING-04, ADR-0003):
//   - UTF-8, no insignificant whitespace, object keys sorted by their UTF-8
//     bytes. With duplicate keys the last one wins, as in Postgres jsonb.
//   - Numbers are exact decimals in shortest fixed-point form: 1.0 and 1 are
//     both "1", 1e3 is "1000", -0 is "0". Exponents beyond ±1000 are
//     rejected, since they cannot be stored as Postgres numeric safely.
//   - Strings may not contain U+0000, which Postgres text and jsonb reject.
//   - Times (FormatTime) are RFC 3339 in UTC with exactly 6 fraction digits.
package canonjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

const maxExponent = 1000

// ErrInvalid wraps every error for input that has no canonical form.
var ErrInvalid = errors.New("canonjson: invalid input")

// Parse decodes exactly one JSON value. Numbers stay exact (json.Number).
// The result holds only nil, bool, string, json.Number, []any, and
// map[string]any.
func Parse(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing data after JSON value", ErrInvalid)
	}
	return v, nil
}

// Canonicalize returns the canonical form of a JSON document.
func Canonicalize(raw []byte) ([]byte, error) {
	v, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	return Marshal(v)
}

// Marshal encodes a value made of nil, bool, string, json.Number,
// decimal.Decimal, int64, []any, and map[string]any in canonical form.
func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := encode(&buf, v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// FormatTime is the canonical text of a timestamp. Postgres stores
// microseconds, so finer precision is dropped.
func FormatTime(t time.Time) string {
	return t.UTC().Truncate(time.Microsecond).Format("2006-01-02T15:04:05.000000Z")
}

// NormalizeNumber returns the canonical text of a JSON number.
func NormalizeNumber(s string) (string, error) {
	d, err := decimal.NewFromString(s)
	if err != nil {
		return "", fmt.Errorf("%w: number %q", ErrInvalid, s)
	}
	return normalizeDecimal(d)
}

func normalizeDecimal(d decimal.Decimal) (string, error) {
	if e := d.Exponent(); e > maxExponent || e < -maxExponent {
		return "", fmt.Errorf("%w: number exponent out of range", ErrInvalid)
	}
	return d.String(), nil
}

func encode(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if x {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case string:
		return encodeString(buf, x)
	case json.Number:
		s, err := NormalizeNumber(string(x))
		if err != nil {
			return err
		}
		buf.WriteString(s)
	case decimal.Decimal:
		s, err := normalizeDecimal(x)
		if err != nil {
			return err
		}
		buf.WriteString(s)
	case int64:
		buf.WriteString(decimal.NewFromInt(x).String())
	case []any:
		buf.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := encode(buf, e); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := encodeString(buf, k); err != nil {
				return err
			}
			buf.WriteByte(':')
			if err := encode(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		return fmt.Errorf("%w: unsupported type %T", ErrInvalid, v)
	}
	return nil
}

func encodeString(buf *bytes.Buffer, s string) error {
	if strings.IndexByte(s, 0) >= 0 {
		return fmt.Errorf("%w: string contains U+0000", ErrInvalid)
	}
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	buf.Truncate(buf.Len() - 1) // Encode appends a newline
	return nil
}
