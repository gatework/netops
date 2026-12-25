// Package ipset provides immutable sets of IPv4 and IPv6 addresses.
// A Set is a sorted list of disjoint, non-adjacent closed ranges. The zero
// value is empty. IPv4 sorts before IPv6. As in net/netip, IPv4-mapped IPv6
// addresses are IPv6. Callers wanting IPv4 semantics must normalize at both
// construction and lookup. Zones are not part of the address domain.
//
// All published arrays are read-only. Set values and All iterators can be
// copied and read concurrently. A Builder is mutable. Assignment and
// UnmarshalText require exclusive access to the destination variable.
//
// New and Build take O(n log n) time. Point and prefix tests take O(log n).
// Binary set operations take O(n+m) time, where n and m are range counts.
// No operation enumerates the individual addresses of a range.
package ipset
