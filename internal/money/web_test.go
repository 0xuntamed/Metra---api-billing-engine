package money

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The dashboard formats amounts from its own copy of the minor-unit table
// (D7); this keeps the copy exact.
func TestWebCurrencyTableMatches(t *testing.T) {
	raw, err := os.ReadFile("../../web/lib/currencies.json")
	require.NoError(t, err)
	var web map[string]int
	require.NoError(t, json.Unmarshal(raw, &web))
	assert.Equal(t, exponents, web)
}
