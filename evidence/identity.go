package evidence

// IdentityStatus describes the inventory identity observed on a live session.
// A device key alone does not attest to the identity of the connected peer.
type IdentityStatus string

// Missing proof cannot establish a match.
const (
	IdentityMatched     IdentityStatus = "matched"
	IdentityMismatch    IdentityStatus = "mismatch"
	IdentityUnavailable IdentityStatus = "unavailable"
)

// Valid reports whether the status is an explicit result.
func (s IdentityStatus) Valid() bool {
	return s == IdentityMatched || s == IdentityMismatch || s == IdentityUnavailable
}
