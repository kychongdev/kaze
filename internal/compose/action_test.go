package compose

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWholeCharacters(t *testing.T) {
	t.Parallel()

	text, rest := wholeCharacters([]byte("pulling"))
	assert.Equal(t, "pulling", text)
	assert.Empty(t, rest)

	text, rest = wholeCharacters(nil)
	assert.Empty(t, text)
	assert.Empty(t, rest)

	// "✔" is three bytes. Output is cut by size, so a cut can fall
	// anywhere inside it.
	done := []byte("done ✔")

	for cut := 1; cut <= 2; cut++ {
		text, rest = wholeCharacters(done[:len(done)-cut])
		assert.Equal(t, "done ", text, "cut %d bytes short", cut)
		assert.Len(t, rest, 3-cut)

		// With the next piece the character is whole again.
		joined, left := wholeCharacters(append(rest, done[len(done)-cut:]...))
		assert.Equal(t, "✔", joined)
		assert.Empty(t, left)
	}

	// Bytes that are no text are passed on, not held back for ever.
	text, rest = wholeCharacters([]byte{'a', 0xff})
	assert.Equal(t, "a\xff", text)
	assert.Empty(t, rest)

	text, rest = wholeCharacters([]byte(strings.Repeat("é", 100)))
	assert.Equal(t, strings.Repeat("é", 100), text)
	assert.Empty(t, rest)
}
