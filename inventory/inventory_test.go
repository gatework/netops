package inventory_test

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/inventory"
)

const file = `
defaults: {platform: h3c_wireless, site: hq, labels: {tier: prod}}
devices:
  - {id: ac1, name: AC1, mgmt: 192.0.2.1, role: ac}
  - {name: AC2, mgmt: 192.0.2.2, site: branch, labels: {rack: r2}}
  - {name: AC3, mgmt: 192.0.2.1}
`

func TestLoad(t *testing.T) {
	t.Parallel()
	devices, err := inventory.DecodeFile([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	extra := inventory.Static{Label: "override", Records: []device.Device{{ID: "ac1", Name: "AC1-new", Mgmt: netip.MustParseAddr("192.0.2.1")}}}
	inv, reports, _, err := inventory.Load(t.Context(), inventory.Static{Label: "file", Records: devices}, extra)
	if err != nil {
		t.Fatal(err)
	}
	if reports[0].Dropped["duplicate_address"] != 1 {
		t.Errorf("duplicate not reported: %+v", reports[0])
	}
	if d, _ := inv.Lookup("ac1"); d.Name != "AC1-new" {
		t.Errorf("later source did not win: %+v", d)
	}
	if d, _ := inv.ByAddr(netip.MustParseAddr("192.0.2.2")); d.Site != "branch" || d.Platform != "h3c_wireless" || d.Labels["tier"] != "prod" || d.Labels["rack"] != "r2" {
		t.Errorf("defaults not applied: %+v", d)
	}
	if _, err := inventory.DecodeFile([]byte("devices: [{label: x}]")); !errors.Is(err, inventory.ErrInvalid) {
		t.Errorf("unknown key: %v", err)
	}
}

func TestDecodeFileRequiresOneDocument(t *testing.T) {
	for _, suffix := range []string{"---\ndevices: []\n", "---\n", "---\n[invalid"} {
		if _, err := inventory.DecodeFile([]byte(file + suffix)); !errors.Is(err, inventory.ErrInvalid) {
			t.Errorf("accepted trailing document %q: %v", suffix, err)
		}
	}
}

func TestNetdiscoConfig_Validate(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]inventory.NetdiscoConfig{
		"plain http":  {URL: "http://nd.example"},
		"user in url": {URL: "https://u:p@nd.example"},
		"no query":    {Source: inventory.NetdiscoPostgres},
		"bad cache":   {URL: "https://nd.example", CacheMode: "sometimes"},
		"bad rule":    {URL: "https://nd.example", DeviceRules: []inventory.DeviceRule{{Vendor: "h3c"}}},
	} {
		if err := c.Validate(); !errors.Is(err, inventory.ErrInvalid) {
			t.Errorf("%s accepted", name)
		}
	}
	if err := (inventory.NetdiscoConfig{URL: "https://nd.example"}).Validate(); err != nil {
		t.Error(err)
	}
}

func ExampleDecodeFile() {
	ds, _ := inventory.DecodeFile([]byte("defaults: {platform: cisco_nxos}\ndevices:\n  - {name: leaf1, mgmt: 192.0.2.11, role: leaf}\n"))
	fmt.Println(ds[0].Name, ds[0].Mgmt, ds[0].Platform, ds[0].Role)
	// Output: leaf1 192.0.2.11 cisco_nxos leaf
}

func TestReadFileRequiresUniqueIdentity(t *testing.T) {
	for _, tc := range []struct{ name, second, reason string }{
		{"duplicate address", "{id: other, mgmt: 192.0.2.1}", "duplicate_address"},
		{"duplicate id", "{id: ac1, mgmt: 192.0.2.2}", "duplicate_id"},
		{"distinct devices", "{id: other, mgmt: 192.0.2.2}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "inventory.yml")
			if err := os.WriteFile(path, []byte("devices:\n  - {id: ac1, mgmt: 192.0.2.1}\n  - "+tc.second+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			inv, err := inventory.ReadFile(t.Context(), path)
			if tc.reason != "" {
				if inv != nil || !errors.Is(err, inventory.ErrInvalid) || !strings.Contains(err.Error(), tc.reason) {
					t.Fatalf("inventory=%v err=%v", inv, err)
				}
			} else if err != nil || inv.Len() != 2 {
				t.Fatalf("inventory=%v err=%v", inv, err)
			}
		})
	}
}

func TestExecutionOwnerDefaultsCannotOverrideADevice(t *testing.T) {
	t.Parallel()
	const defaults = "defaults: {execution_owner: motor}\n"
	for _, owner := range []string{"", "motor", "cli"} {
		b := defaults + "devices: [{mgmt: 192.0.2.1, execution_owner: " + owner + "}]"
		ds, err := inventory.DecodeFile([]byte(b))
		if owner == "cli" {
			if !errors.Is(err, inventory.ErrInvalid) || len(ds) != 0 {
				t.Fatalf("accepted conflicting owner: %v %v", ds, err)
			}
			continue
		}
		if err != nil || len(ds) != 1 || ds[0].ExecutionOwner != "motor" {
			t.Fatalf("lost owner: %v %v", ds, err)
		}
	}
}
