package facts_test

import (
	"errors"
	"testing"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/facts"
)

func TestProbe(t *testing.T) {
	t.Parallel()
	p := facts.Probe{Commands: []string{"version"}, Decode: func(outputs []string) (facts.Facts, error) { return facts.Facts{Version: outputs[0]}, nil }}
	for _, bad := range [][]string{nil, {""}, {"a", "b"}} {
		if _, err := p.Parse(bad); !errors.Is(err, facts.ErrUnrecognized) {
			t.Fatalf("accepted %q", bad)
		}
	}
	if got, err := p.Parse([]string{"1.2"}); err != nil || got.Version != "1.2" {
		t.Fatalf("got %+v: %v", got, err)
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	d := device.Device{Name: "core-sw", Model: "H3C S6800-54QF", Version: "7.1.070"}
	if m := facts.Compare(d, facts.Facts{Hostname: "CORE-SW", Model: "S6800-54QF", Version: "7.1.070, Release 6126P20"}); len(m) != 0 {
		t.Errorf("matching facts: %+v", m)
	}
	m := facts.Compare(d, facts.Facts{Hostname: "core-sw-2", Model: "S5560X", Version: "7.1.064"})
	if len(m) != 3 || m[0].Field != "name" || m[1].Field != "model" || m[2].Field != "version" {
		t.Errorf("mismatches = %+v", m)
	}
	if m := facts.Compare(device.Device{}, facts.Facts{Version: "1"}); len(m) != 0 {
		t.Errorf("empty inventory compared: %+v", m)
	}
}
