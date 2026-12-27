package neighbor_test

import (
	"errors"
	"testing"

	"github.com/gatework/netops/v2/iface"
	"github.com/gatework/netops/v2/neighbor"
)

func TestProbe(t *testing.T) {
	t.Parallel()
	p := neighbor.Probe{Command: "peers", Protocol: neighbor.LLDP,
		Count: func(string) (int, bool) { return 1, false },
		Decode: func(s string) ([]neighbor.Neighbor, error) {
			if s == "" {
				return nil, nil
			}
			return []neighbor.Neighbor{{LocalPort: s}}, nil
		},
	}
	if _, err := p.Parse(""); !errors.Is(err, neighbor.ErrParse) {
		t.Fatal("missing row accepted")
	}
	ns, err := p.Parse("Port1")
	if err != nil || len(ns) != 1 || ns[0].Protocol != neighbor.LLDP {
		t.Fatalf("got %v: %v", ns, err)
	}
	if grouped := neighbor.ByLocalPort(ns, iface.Names{}); len(grouped["port1"]) != 1 {
		t.Fatalf("grouped: %v", grouped)
	}
}

func TestIssue(t *testing.T) {
	t.Parallel()
	tests := map[neighbor.Neighbor]string{
		{System: "peer", Port: "Gi1/0/1"}: "",
		{System: "--", Port: "Gi1/0/1"}:   neighbor.IssueUnknownSystem,
		{System: "peer", Port: "N/A"}:     neighbor.IssueUnknownPort,
		{System: "peer", Port: ""}:        neighbor.IssueUnknownPort,
	}
	for n, want := range tests {
		if got := n.Issue(); got != want {
			t.Errorf("%+v: %q, want %q", n, got, want)
		}
	}
}
