package cli

import (
	"fmt"

	"github.com/gatework/netops/v2/evidence"
)

// ConfirmDigest binds an operator's --confirm argument to the full digest of
// the reviewed plan. Call it before opening a device session or starting an attempt.
func ConfirmDigest(reviewed evidence.Digest, supplied string) error {
	if !reviewed.Valid() {
		return fmt.Errorf("%w: 计划摘要无效", evidence.ErrInvalid)
	}
	if supplied != string(reviewed) {
		return fmt.Errorf("%w: --confirm 须与已审阅计划的完整 SHA-256 摘要一致", ErrUsage)
	}
	return nil
}
