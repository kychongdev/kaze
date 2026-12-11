// Package clamp converts integers to narrower types for values that were
// checked to fit before. A value out of range is clamped to the nearest end
// of the type, never wrapped around, so a missed check cannot turn a large
// number into a negative one.
package clamp

import "math"

// Int16 converts value to an int16.
func Int16(value int64) int16 {
	if value < math.MinInt16 {
		return math.MinInt16
	}

	if value > math.MaxInt16 {
		return math.MaxInt16
	}

	return int16(value)
}

// Int32 converts value to an int32.
func Int32(value int64) int32 {
	if value < math.MinInt32 {
		return math.MinInt32
	}

	if value > math.MaxInt32 {
		return math.MaxInt32
	}

	return int32(value)
}

// Uint16 converts value to a uint16.
func Uint16(value int64) uint16 {
	if value < 0 {
		return 0
	}

	if value > math.MaxUint16 {
		return math.MaxUint16
	}

	return uint16(value)
}

// Uint32 converts value to a uint32.
func Uint32(value int64) uint32 {
	if value < 0 {
		return 0
	}

	if value > math.MaxUint32 {
		return math.MaxUint32
	}

	return uint32(value)
}

// Int64FromUint converts value to an int64.
func Int64FromUint(value uint64) int64 {
	if value > math.MaxInt64 {
		return math.MaxInt64
	}

	return int64(value)
}

// IntFromUint converts value, such as a file descriptor, to an int.
func IntFromUint(value uint64) int {
	if value > math.MaxInt {
		return math.MaxInt
	}

	return int(value)
}

// Uint16FromUint converts value to a uint16.
func Uint16FromUint(value uint64) uint16 {
	if value > math.MaxUint16 {
		return math.MaxUint16
	}

	return uint16(value)
}

// Uint8FromUint converts value to a uint8.
func Uint8FromUint(value uint64) uint8 {
	if value > math.MaxUint8 {
		return math.MaxUint8
	}

	return uint8(value)
}
