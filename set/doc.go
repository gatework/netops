// Package set represents immutable integer sets using closed ranges.
// For IPv4 and IPv6 addresses use github.com/gatework/netops/v2/set/ipset.
//
// A Set is a small value. The zero value is empty. Ranges are sorted,
// disjoint, and non-adjacent. Costs depend on the number of ranges, even
// when a single range covers the entire uint64 domain.
//
// New and Builder.Add accept endpoints in either order. Parse and Compact
// use decimal range lists such as "1-4,7" for VLANs and ports. Parse rejects
// descending ranges. Len counts ranges and Size counts individual members.
//
// Stored arrays are immutable after publication. Assignment, operations
// returning a Set, and All snapshots may share them. Ranges returns a copy.
// Concurrent reads are safe. As with any variable, assignment and decoding
// via UnmarshalText require exclusive access to the destination variable.
// Builders are mutable and must not be shared without synchronization.
package set
