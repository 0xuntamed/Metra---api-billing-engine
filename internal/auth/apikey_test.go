package auth

import (
	"crypto/sha256"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateKeyFormat(t *testing.T) {
	k, err := GenerateKey()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(k, "mtr_"))
	assert.Len(t, k, keyLength)
	assert.True(t, wellFormed(k))
	assert.Equal(t, k[:8], displayPrefix(k))
}

func TestGenerateKeyIsUnique(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		k, err := GenerateKey()
		require.NoError(t, err)
		require.False(t, seen[k], "duplicate key")
		seen[k] = true
	}
}

// FR-AUTH-01: the stored form is the SHA-256 of the plain key.
func TestHashKey(t *testing.T) {
	want := sha256.Sum256([]byte("mtr_abc"))
	assert.Equal(t, want[:], HashKey("mtr_abc"))
	assert.Equal(t, HashKey("mtr_abc"), HashKey("mtr_abc"))
	assert.NotEqual(t, HashKey("mtr_abc"), HashKey("mtr_abd"))
}

func TestWellFormed(t *testing.T) {
	good, err := GenerateKey()
	require.NoError(t, err)

	for name, s := range map[string]string{
		"empty":       "",
		"no scheme":   strings.Repeat("a", keyLength),
		"wrong case":  "MTR_" + good[4:],
		"too short":   good[:keyLength-1],
		"too long":    good + "a",
		"bad base64":  "mtr_" + strings.Repeat("*", keyLength-4),
		"with spaces": "mtr_" + strings.Repeat(" ", keyLength-4),
	} {
		t.Run(name, func(t *testing.T) { assert.False(t, wellFormed(s)) })
	}
}
