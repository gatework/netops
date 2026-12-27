package snapshot_test

import "github.com/gatework/netops/v2/evidence"

func sha(s string) string { return string(evidence.DigestString(s)) }
