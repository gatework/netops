package set

// Relation classifies the receiver relative to another set, not a sort order.
type Relation uint8

const (
	// RelationUnknown is the zero value. Compare never returns it.
	RelationUnknown Relation = iota
	// RelationEqual includes the case of two empty sets.
	RelationEqual
	// RelationSuperset means the receiver strictly contains the other set.
	RelationSuperset
	// RelationSubset means the receiver is a strict subset of the other set.
	RelationSubset
	_ // 4 was RelationOther before overlap and disjointness were distinguished.
	// RelationOverlap means the sets intersect but neither contains the other.
	RelationOverlap
	// RelationDisjoint means two non-empty sets have no members in common.
	RelationDisjoint
)

// Valid reports whether r is a possible result of Compare.
func (r Relation) Valid() bool {
	return r >= RelationEqual && r <= RelationSubset || r == RelationOverlap || r == RelationDisjoint
}

// String returns the lower-case name of the relation.
func (r Relation) String() string {
	switch r {
	case RelationUnknown:
		return "unknown"
	case RelationEqual:
		return "equal"
	case RelationSuperset:
		return "superset"
	case RelationSubset:
		return "subset"
	case RelationOverlap:
		return "overlap"
	case RelationDisjoint:
		return "disjoint"
	default:
		return "invalid"
	}
}
