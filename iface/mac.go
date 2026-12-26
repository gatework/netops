package iface

import (
	"encoding/hex"
	"strings"
)

// MAC is an IEEE 48-bit address. Consumers decide whether the zero address
// represents an absent field or a reported value.
type MAC [6]byte

// ParseMAC accepts bare hexadecimal and common device separators. User input
// normalization, wildcards and the interpretation of station IDs stay local.
func ParseMAC(s string) (MAC, bool) {
	s = strings.TrimSpace(s)
	var digits [12]byte
	group := 12
	switch len(s) {
	case 12:
	case 14:
		group = 4
	case 17:
		group = 2
	default:
		return MAC{}, false
	}
	if group < 12 && s[group] != ':' && s[group] != '-' && s[group] != '.' {
		return MAC{}, false
	}
	for i := range digits {
		pos := i + i/group
		if i > 0 && i%group == 0 && s[pos-1] != s[group] {
			return MAC{}, false
		}
		digits[i] = s[pos]
	}
	var m MAC
	if _, err := hex.Decode(m[:], digits[:]); err != nil {
		return MAC{}, false
	}
	return m, true
}

// Hex returns the 12 lowercase digits.
func (m MAC) Hex() string { return hex.EncodeToString(m[:]) }

// Dotted renders three groups of four digits.
func (m MAC) Dotted() string { h := m.Hex(); return h[:4] + "." + h[4:8] + "." + h[8:] }

// String renders the lowercase colon-delimited address.
func (m MAC) String() string {
	const digits = "0123456789abcdef"
	var out [17]byte
	for i, b := range m {
		if i > 0 {
			out[i*3-1] = ':'
		}
		out[i*3], out[i*3+1] = digits[b>>4], digits[b&15]
	}
	return string(out[:])
}
