package secret

import (
	"bytes"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testKey(fill byte) []byte {
	return bytes.Repeat([]byte{fill}, KeySize)
}

func TestNewSealer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		key     []byte
		wantErr error
	}{
		{name: "right size", key: testKey(1)},
		{name: "too short", key: make([]byte, KeySize-1), wantErr: ErrKeySize},
		{name: "too long", key: make([]byte, KeySize+1), wantErr: ErrKeySize},
		{name: "empty", key: nil, wantErr: ErrKeySize},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sealer, err := NewSealer(tt.key)

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, sealer)

				return
			}

			require.NoError(t, err)
			assert.NotNil(t, sealer)
		})
	}
}

func TestSealer_Seal(t *testing.T) {
	t.Parallel()

	sealer, err := NewSealer(testKey(1))
	require.NoError(t, err)

	plaintext := []byte("JBSWY3DPEHPK3PXP")

	first, err := sealer.Seal(plaintext)
	require.NoError(t, err)

	second, err := sealer.Seal(plaintext)
	require.NoError(t, err)

	assert.NotContains(t, string(first), string(plaintext), "the plaintext must not be readable")
	assert.NotEqual(t, first, second, "sealing twice must not give the same bytes")
}

func TestSealer_Open(t *testing.T) {
	t.Parallel()

	sealer, err := NewSealer(testKey(1))
	require.NoError(t, err)

	other, err := NewSealer(testKey(2))
	require.NoError(t, err)

	plaintext := []byte("JBSWY3DPEHPK3PXP")

	sealed, err := sealer.Seal(plaintext)
	require.NoError(t, err)

	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1

	tests := []struct {
		name    string
		sealer  *Sealer
		sealed  []byte
		want    []byte
		wantErr error
	}{
		{name: "round trip", sealer: sealer, sealed: sealed, want: plaintext},
		{name: "wrong key", sealer: other, sealed: sealed, wantErr: ErrMalformed},
		{name: "tampered", sealer: sealer, sealed: tampered, wantErr: ErrMalformed},
		{name: "truncated", sealer: sealer, sealed: sealed[:4], wantErr: ErrMalformed},
		{name: "empty", sealer: sealer, sealed: nil, wantErr: ErrMalformed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := tt.sealer.Open(tt.sealed)

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNewToken(t *testing.T) {
	t.Parallel()

	token, hash, err := NewToken()
	require.NoError(t, err)

	other, _, err := NewToken()
	require.NoError(t, err)

	assert.NotEqual(t, token, other, "two tokens must differ")
	assert.GreaterOrEqual(t, len(token), 40, "a token must carry 32 bytes of randomness")
	assert.Equal(t, hash, HashToken(token), "the returned hash must be the hash of the token")
}

func TestHashToken(t *testing.T) {
	t.Parallel()

	first := HashToken("a")
	again := HashToken("a")
	other := HashToken("b")

	assert.Equal(t, first, again, "the same token must always give the same hash")
	assert.NotEqual(t, first, other)
	assert.Len(t, first, 32)
}

func TestNewKey(t *testing.T) {
	t.Parallel()

	key, err := NewKey()
	require.NoError(t, err)

	raw, err := base64.StdEncoding.DecodeString(key)
	require.NoError(t, err)
	assert.Len(t, raw, KeySize)

	other, err := NewKey()
	require.NoError(t, err)
	assert.NotEqual(t, key, other)
}
