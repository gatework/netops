// Package interval implements closed-range algebra for integer and IP sets.
// Except for Normalize, inputs are canonical: sorted, with no overlaps or
// adjacent spans. Inputs stay read-only. Results may share their storage.
package interval
