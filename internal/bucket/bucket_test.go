package bucket

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPackUnpack(t *testing.T) {
	t.Parallel()

	identity, recipient, err := NewKey()
	require.NoError(t, err)

	again, err := RecipientOf(identity)
	require.NoError(t, err)
	assert.Equal(t, recipient, again)

	content := bytes.Repeat([]byte("kaze volume data "), 10_000)

	var packed bytes.Buffer

	packer, err := Pack(&packed, recipient)
	require.NoError(t, err)

	_, err = packer.Write(content)
	require.NoError(t, err)
	require.NoError(t, packer.Close())
	assert.Less(t, packed.Len(), len(content)/10, "compressed")
	assert.NotContains(t, packed.String(), "kaze volume data", "encrypted")

	unpacked, err := Unpack(bytes.NewReader(packed.Bytes()), identity)
	require.NoError(t, err)

	got, err := io.ReadAll(unpacked)
	require.NoError(t, err)
	require.NoError(t, unpacked.Close())
	assert.Equal(t, content, got)

	other, _, err := NewKey()
	require.NoError(t, err)

	_, err = Unpack(bytes.NewReader(packed.Bytes()), other)
	require.ErrorIs(t, err, ErrWrongKey)
}

func TestJoin(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "kaze/s1/db/x.tar", Join("/kaze/", "", "s1", "db/", "x.tar"))
	assert.Equal(t, ".kaze-check", Join("", checkKey))
}
