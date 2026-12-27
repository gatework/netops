package iface_test

import (
	"testing"

	"github.com/gatework/netops/v2/iface"
)

func TestMACIdentity(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"0A1122334455", "0A11-2233-4455", "0a11.2233.4455", "0A:11:22:33:44:55", " 0A-11-22-33-44-55 "} {
		m, ok := iface.ParseMAC(v)
		if !ok || m.Hex() != "0a1122334455" || m.String() != "0a:11:22:33:44:55" || m.Dotted() != "0a11.2233.4455" {
			t.Fatalf("failed to normalize %q: %v", v, m)
		}
	}
	for _, v := range []string{"", "0a:11-22:33:44:55", "0a11.2233.4455.", "0a112233445g", "0a11 2233 4455", "0a11223344:55", "0a11223344556677"} {
		if _, ok := iface.ParseMAC(v); ok {
			t.Errorf("accepted %q", v)
		}
	}
}
