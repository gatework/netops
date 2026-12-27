package ipset

import (
	"net/netip"

	"github.com/gatework/netops/v2/set/internal/interval"
)

// Builder accumulates ranges for a single sort and merge. An invalid
// addition makes every Build fail until Reset, preventing partial results.
// Its zero value is ready for use. Do not copy a Builder after first use.
type Builder struct {
	buf interval.Buffer[netip.Addr]
	err error
}

// AddAddr includes one valid, unzoned address.
func (b *Builder) AddAddr(addr netip.Addr) { b.AddRange(addr, addr) }

// AddRange includes a closed range. Endpoints must be valid, unzoned,
// in ascending order and of the same family.
func (b *Builder) AddRange(from, to netip.Addr) {
	if b.err != nil {
		return
	}
	if !validRange(from, to) {
		b.err = ErrInvalidAddress
		return
	}
	b.buf.Add(interval.Span[netip.Addr]{Min: from, Max: to})
}

// AddPrefix includes all addresses in p, masking any host bits.
func (b *Builder) AddPrefix(p netip.Prefix) {
	if b.err != nil {
		return
	}
	if !p.IsValid() {
		b.err = ErrInvalidAddress
		return
	}
	b.buf.Add(prefixSpan(p))
}

// AddSet includes every address of s.
func (b *Builder) AddSet(s Set) {
	if b.err != nil {
		return
	}
	b.buf.AddSet(s.ranges)
}

// Build returns an independent snapshot or the empty set and an error.
func (b *Builder) Build() (Set, error) {
	if b.err != nil {
		return Set{}, b.err
	}
	return Set{ranges: b.buf.Build(normalize)}, nil
}

// Reset discards additions and any previous error.
func (b *Builder) Reset() { *b = Builder{} }
