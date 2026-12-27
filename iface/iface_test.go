package iface_test

import (
	"testing"

	"github.com/gatework/netops/v2/iface"
)

func TestNames(t *testing.T) {
	t.Parallel()
	names, err := iface.NewNames(iface.Family{Pattern: "port|p", Stem: "port", Short: "P", Long: "Port"})
	if err != nil {
		t.Fatal(err)
	}
	if !names.Known("P1") || !names.Equal("P1", "port 1") || names.Short("port1") != "P1" || names.Long("p 1") != "Port1" {
		t.Fatal("interface spelling rules did not apply")
	}
	if (iface.Names{}).Equal("P1", "port1") || !names.Equal("OTHER1", "other1") {
		t.Fatal("unexpected fallback")
	}
	if iface.Safe("P1; extra") || !iface.Safe("P1/1") {
		t.Fatal("invalid command name validation")
	}
	for _, pattern := range []string{"", "(", "(p)"} {
		if _, err := iface.NewNames(iface.Family{Pattern: pattern, Stem: "port", Short: "P"}); err == nil {
			t.Fatalf("accepted %q", pattern)
		}
	}
}
