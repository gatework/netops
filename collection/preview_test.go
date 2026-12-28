package collection_test

import (
	"net/netip"
	"testing"

	"github.com/gatework/netops/v2/collection"
	"github.com/gatework/netops/v2/device"
)

func TestDecodePreview(t *testing.T) {
	t.Parallel()
	type row = map[string]any
	d := device.Device{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.1")}
	execute := func(result row) (collection.Preview, error) {
		return collection.DecodePreview(row{"status": "ok", "result": result})
	}
	for _, r := range []row{
		nil,
		{"targets": []device.Device{d, d}},
		{"targets": []device.Device{d}, "dynamic_pending": true},
		{"devices": []row{{"device": d, "status": "unsupported"}}},
		{"devices": []row{{"device": d, "unsupported": []string{"cpu"}}}},
		{"devices": []row{{"device": d}}, "targets": []device.Device{d}},
	} {
		if _, err := execute(r); err == nil {
			t.Fatalf("ambiguous preview accepted: %v", r)
		}
	}
	for _, r := range []row{
		{"targets": []device.Device{d}, "plan": row{"requested_dimensions": []string{"cpu"}}},
		{"devices": []row{{"device": d}}, "dimensions": []string{"cpu"}},
	} {
		p, err := execute(r)
		if err != nil || len(p.Targets) != 1 || p.Targets[0].ID != "a" || len(p.Dimensions) != 1 || p.Dimensions[0] != "cpu" {
			t.Fatal(p, err)
		}
	}
}
