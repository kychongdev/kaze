package identity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHashPassword(t *testing.T) {
	t.Parallel()

	first, err := hashPassword("correct horse battery")
	require.NoError(t, err)

	second, err := hashPassword("correct horse battery")
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(first, "$argon2id$v=19$m=65536,t=3,p=4$"), "got %q", first)
	assert.NotEqual(t, first, second, "each hash must use its own salt")
	assert.NotContains(t, first, "correct horse battery")
}

func TestVerifyPassword(t *testing.T) {
	t.Parallel()

	hash, err := hashPassword("correct horse battery")
	require.NoError(t, err)

	tests := []struct {
		name     string
		encoded  string
		password string
		expected bool
		wantErr  bool
	}{
		{name: "right password", encoded: hash, password: "correct horse battery", expected: true},
		{name: "wrong password", encoded: hash, password: "correct horse batterz"},
		{name: "empty password", encoded: hash, password: ""},
		{name: "password over the length limit", encoded: hash, password: strings.Repeat("a", maxPasswordLength+1)},
		{name: "not a hash", encoded: "plaintext", password: "x", wantErr: true},
		{name: "other algorithm", encoded: strings.Replace(hash, "argon2id", "argon2i", 1), password: "x", wantErr: true},
		{name: "other version", encoded: strings.Replace(hash, "v=19", "v=16", 1), password: "x", wantErr: true},
		{
			// A tampered row must not be able to make one login use 4 GiB.
			name:     "memory cost above the limit",
			encoded:  strings.Replace(hash, "m=65536", "m=4194304", 1),
			password: "x",
			wantErr:  true,
		},
		{name: "time cost above the limit", encoded: strings.Replace(hash, "t=3", "t=99", 1), password: "x", wantErr: true},
		{name: "zero threads", encoded: strings.Replace(hash, "p=4", "p=0", 1), password: "x", wantErr: true},
		{name: "salt is not base64", encoded: "$argon2id$v=19$m=65536,t=3,p=4$!!!$AAAA", password: "x", wantErr: true},
		{name: "empty key", encoded: "$argon2id$v=19$m=65536,t=3,p=4$AAAA$", password: "x", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := verifyPassword(tt.encoded, tt.password)

			if tt.wantErr {
				require.ErrorIs(t, err, errMalformedHash)
				assert.False(t, got)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestBurnPasswordCheck(t *testing.T) {
	t.Parallel()

	require.NoError(t, burnPasswordCheck("anything at all"))
}
