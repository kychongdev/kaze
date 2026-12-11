package clamp

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClamp(t *testing.T) {
	t.Parallel()

	assert.Equal(t, int16(1439), Int16(1439))
	assert.Equal(t, int16(math.MaxInt16), Int16(1<<20))
	assert.Equal(t, int16(math.MinInt16), Int16(-1<<20))

	assert.Equal(t, int32(-1), Int32(-1))
	assert.Equal(t, int32(math.MaxInt32), Int32(math.MaxInt64))
	assert.Equal(t, int32(math.MinInt32), Int32(math.MinInt64))

	assert.Equal(t, uint16(8080), Uint16(8080))
	assert.Equal(t, uint16(0), Uint16(-1))
	assert.Equal(t, uint16(math.MaxUint16), Uint16(1<<20))

	assert.Equal(t, uint32(0), Uint32(-5))
	assert.Equal(t, uint32(math.MaxUint32), Uint32(math.MaxInt64))

	assert.Equal(t, int64(42), Int64FromUint(42))
	assert.Equal(t, int64(math.MaxInt64), Int64FromUint(math.MaxUint64))

	assert.Equal(t, 3, IntFromUint(3))
	assert.Equal(t, uint16(math.MaxUint16), Uint16FromUint(1<<40))
	assert.Equal(t, uint8(7), Uint8FromUint(7))
	assert.Equal(t, uint8(math.MaxUint8), Uint8FromUint(300))
}
