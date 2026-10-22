package pagecursor

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRoundTrip(t *testing.T) {
	at := time.Date(2026, 10, 1, 12, 30, 0, 123456000, time.FixedZone("", 3600))
	id := uuid.New()
	gotAt, gotID, err := Decode(Encode(at, id))
	require.NoError(t, err)
	assert.True(t, at.Equal(gotAt))
	assert.Equal(t, id, gotID)
}

func TestDecodeRejectsGarbage(t *testing.T) {
	for _, s := range []string{"!!", Encode(time.Now(), uuid.New())[:10], "bm8tc2VwYXJhdG9y"} {
		_, _, err := Decode(s)
		assert.Error(t, err, s)
	}
}
