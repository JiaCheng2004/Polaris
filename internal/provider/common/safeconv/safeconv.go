// Package safeconv converts the lengths of binary formats without overflow.
package safeconv

import (
	"fmt"
	"math"
)

func Uint32FromInt(label string, value int) (uint32, error) {
	if value < 0 || uint64(value) > math.MaxUint32 {
		return 0, fmt.Errorf("%s %d exceeds uint32 range", label, value)
	}
	return uint32(value), nil
}

func IntFromUint32(label string, value uint32) (int, error) {
	if uint64(value) > uint64(math.MaxInt) {
		return 0, fmt.Errorf("%s %d exceeds int range", label, value)
	}
	return int(value), nil
}
