package interval

import (
	"errors"
	"strings"
)

const (
	// MaxBytes bounds an untrusted textual list before scanning or copying.
	MaxBytes = 8 << 20
	// MaxItems bounds allocation before normalization, counting duplicates.
	MaxItems = 1 << 16
)

// ErrLimit reports a list too large to encode or decode.
var ErrLimit = errors.New("set: range list limit exceeded")

// ItemCount checks both limits before allocating storage for a list.
func ItemCount(s string) (int, error) {
	if len(s) > MaxBytes {
		return 0, ErrLimit
	}
	n := strings.Count(s, ",") + 1
	if n > MaxItems {
		return 0, ErrLimit
	}
	return n, nil
}
