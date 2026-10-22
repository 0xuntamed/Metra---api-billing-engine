package ingest

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// BenchmarkParse measures validation and hashing of one event, the CPU part
// of ingest. Run: go test -run X -bench Parse ./internal/ingest/
func BenchmarkParse(b *testing.B) {
	s := &Service{maxFuture: DefaultMaxFuture}
	now := time.Now()
	raw := json.RawMessage(fmt.Sprintf(
		`{"event_id":"req_8f31c2","customer_id":"cus_acme","event_type":"llm.completion","occurred_at":%q,`+
			`"properties":{"model":"large","input_tokens":812,"output_tokens":390}}`, now.Format(time.RFC3339Nano)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := s.parse(raw, now); err != nil {
			b.Fatal(err)
		}
	}
}
