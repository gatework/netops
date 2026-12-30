package environment_test

import (
	"database/sql"
	"net/netip"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/environment"
)

func TestScopedReplayIsolatesDamagedMembers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	db, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := handoffMember(t)
	a.Projection = nil
	extra := capture.Output{Command: "large unrelated table", Raw: "many rows", RecordedAt: time.Now().UTC()}
	proof := cache.CommandReceipt{Command: extra.Command, Digest: extra.Digest(), ObservedAt: extra.RecordedAt, Source: cache.SourceCollected}
	a.Capture.Outputs = append(a.Capture.Outputs, extra)
	a.Receipt.Dimensions = append(a.Receipt.Dimensions, cache.SummarizeCommands("extra", []cache.CommandReceipt{proof}))
	b := handoffMember(t)
	b.Projection = nil
	b.Device.ID = "other"
	b.Device.Mgmt = netip.MustParseAddr("192.0.2.2")
	b.Receipt.Device = b.Device
	b.Capture.Host = b.Device.Mgmt
	b.Capture.DeviceKey = b.Receipt.DeviceKey()
	c := environment.NewCollection("test", time.Now().UTC())
	c.Devices = []environment.Member{a, b}
	if err := db.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	extraRows, err := environment.CurrentMembersFor(ctx, path, "test", []device.Device{a.Device}, []evidence.Dimension{"extra"})
	if err != nil || len(extraRows) != 1 || len(extraRows[0].ObservationIDs) != 1 || extraRows[0].ObservationIDs[0] != environment.ObservationID(c.ID, a.Receipt.DeviceKey(), 1) {
		t.Fatalf("scoped proof lost original command position: %v %v", extraRows, err)
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE bodies SET body=? WHERE digest=?", []byte("broken"), extra.Digest())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Scoped reads verify every receipt but only materialize the selected bodies.
	for _, cmds := range [][]string{nil, {"show member"}} {
		rows, err := environment.CurrentMembersFor(ctx, path, "test", []device.Device{a.Device}, []evidence.Dimension{"member"}, cmds...)
		if err != nil || len(rows) != 1 || rows[0].Err != nil || rows[0].DeviceKey != a.Receipt.DeviceKey() || rows[0].CollectionID != c.ID || len(rows[0].Capture.Outputs) != 1 {
			t.Fatalf("selected query %v: %+v %v", cmds, rows, err)
		}
		if _, err := environment.MatchCommands(rows[0].Receipt, rows[0].Capture); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := environment.CurrentMembersFor(ctx, path, "test", nil, nil)
	if err != nil || len(rows) != 2 {
		t.Fatalf("mixed query: %v %v", rows, err)
	}
	for _, row := range rows {
		bad := row.DeviceKey == a.Receipt.DeviceKey()
		if (row.Err != nil) != bad || row.Capture.Empty() != bad {
			t.Fatalf("wrong isolation: %+v", row)
		}
	}
	if rows, err := environment.CurrentMembers(ctx, path, "test", nil); err == nil || len(rows) != 0 {
		t.Fatal("strict API accepted partial replay")
	}
	if rows, err := environment.CurrentMembersFor(ctx, path, "other", nil, nil); err != nil || len(rows) != 0 {
		t.Fatal("cross-module results")
	}
}

func TestLocationScopeSurvivesPublicExport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	m := handoffMember(t)
	m.Projection = nil
	c := environment.NewCollection("test", time.Now().UTC())
	c.Devices = []environment.Member{m}
	c.Locations = []environment.Location{{DeviceKey: m.Receipt.DeviceKey(), ObservationID: environment.ObservationID(c.ID, m.Receipt.DeviceKey(), 0), Subject: "row", Kind: "port", Location: "one", Region: "west", VRF: "blue", VNI: 1001, VLAN: 110, ObservedAt: c.Started}}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	dst := root + "/public.sqlite"
	if err := environment.Export(ctx, path, dst, false); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{path, dst} {
		assertLocationCount(t, file, "SELECT count(*) FROM v3_locations WHERE vlan=110 AND vrf='blue' AND vni=1001", 1)
		var region, vrf string
		var vni uint32
		err := environment.Read(ctx, file, func(db *sql.DB) error {
			return db.QueryRowContext(ctx, "SELECT region,vrf,vni FROM v2_locations WHERE subject='row'").Scan(&region, &vrf, &vni)
		})
		if err != nil || region != "west" || vrf != "blue" || vni != 1001 {
			t.Fatalf("scope: %q %q %d %v", region, vrf, vni, err)
		}
	}
}

func TestUnscopedArchiveRemainsReadable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	m := handoffMember(t)
	m.Projection = nil
	c := environment.NewCollection("test", time.Now().UTC())
	c.Devices = []environment.Member{m}
	c.Locations = []environment.Location{{DeviceKey: m.Receipt.DeviceKey(), ObservationID: environment.ObservationID(c.ID, m.Receipt.DeviceKey(), 0), Subject: "legacy", Kind: "port", Location: "one", ObservedAt: c.Started}}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	writer, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP VIEW v3_locations;
 DROP TABLE location_vlans;
 DROP VIEW v2_locations;
			DROP VIEW v1_locations;
			DROP TABLE scoped_locations;
			CREATE VIEW v1_locations AS SELECT collection_id,device_key,observation_id,subject,kind,location,observed_at FROM locations;`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	// Export reads the old schema in place. Its missing scopes remain unknown.
	dst := root + "/public.sqlite"
	if err := environment.Export(ctx, path, dst, false); err != nil {
		t.Fatal(err)
	}
	if err := environment.Read(ctx, path, func(db *sql.DB) error {
		var altered bool
		err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='v2_locations')").Scan(&altered)
		if altered {
			t.Fatal("export modified the source")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	writer, err = environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{path, dst} {
		var count int
		err := environment.Read(ctx, file, func(db *sql.DB) error {
			return db.QueryRowContext(ctx, `SELECT count(*) FROM v2_locations WHERE subject='legacy' AND region IS NULL AND vrf IS NULL AND vni IS NULL`).Scan(&count)
		})
		if err != nil || count != 1 {
			t.Fatalf("lost legacy row %s: count=%d %v", file, count, err)
		}
	}
}

// The same observation can report an endpoint twice on one port. A v2.2
// collector may subsequently write to the upgraded database without scope.
func TestMixedVersionLocationWriters(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	writer, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	m := handoffMember(t)
	m.Projection = nil
	c := environment.NewCollection("fabric", time.Now().UTC())
	c.Devices = []environment.Member{m}
	key := m.Receipt.DeviceKey()
	red := environment.Location{
		DeviceKey: key, ObservationID: environment.ObservationID(c.ID, key, 0),
		Subject: "192.0.2.3", Kind: "port", Location: "Eth1/1", ObservedAt: c.Started,
		Region: "west", VRF: "red", VNI: 1001, VLAN: 10,
	}
	blue := red
	blue.VRF, blue.VNI, blue.VLAN = "blue", 1002, 20
	unlinked := red
	unlinked.ObservationID, unlinked.Subject = "", "no-observation"
	c.Locations = []environment.Location{red, blue, unlinked}
	if err := writer.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := writer.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE scoped_locations SET location_id=location_id+1000"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO locations VALUES(?,?,NULL,?,?,?,?)", c.ID, key, "legacy", "port", red.Location, c.Started.Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	dst := root + "/public.sqlite"
	if err := environment.Export(ctx, path, dst, false); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{path, dst} {
		assertLocationCount(t, file, "SELECT count(*) FROM v1_locations", 4)
		assertLocationCount(t, file, "SELECT count(*) FROM v3_locations WHERE (vlan=10 AND vrf='red') OR (vlan=20 AND vrf='blue')", 3)
		assertLocationCount(t, file, "SELECT count(*) FROM v3_locations WHERE vlan IS NULL AND subject='legacy'", 1)
		assertLocationCount(t, file, "SELECT count(*) FROM v2_locations WHERE subject='legacy' AND region IS NULL AND vrf IS NULL AND vni IS NULL", 1)
		assertLocationCount(t, file, "SELECT count(DISTINCT vrf) FROM v2_locations WHERE subject='192.0.2.3' AND region='west'", 2)
		assertLocationCount(t, file, "SELECT count(*) FROM pragma_table_info('v2_locations') WHERE name='location_id'", 0)
	}
	assertLocationCount(t, path, "SELECT count(*) FROM scoped_locations WHERE location_id>1000", 3)
	assertLocationCount(t, dst, "SELECT count(*) FROM scoped_locations WHERE location_id>1000", 0)
	assertLocationCount(t, dst, "SELECT (SELECT count(*) FROM bodies)+(SELECT count(*) FROM private_members)+(SELECT count(*) FROM private_outputs)", 0)

	if err := writer.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM private_outputs; DELETE FROM observations")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertLocationCount(t, path, "SELECT count(*) FROM scoped_locations", 1)
	assertLocationCount(t, path, "SELECT count(*) FROM location_vlans", 1)
	assertLocationCount(t, path, "SELECT count(*) FROM v2_locations", 2)
	if err := writer.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM locations; DELETE FROM coverage; DELETE FROM private_members; DELETE FROM members")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertLocationCount(t, path, "SELECT count(*) FROM scoped_locations", 0)
}

func assertLocationCount(t *testing.T, file, query string, want int) {
	t.Helper()
	ctx := t.Context()
	var got int
	err := environment.Read(ctx, file, func(db *sql.DB) error {
		return db.QueryRowContext(ctx, query).Scan(&got)
	})
	if err != nil || got != want {
		t.Fatalf("%s in %s: got %d, want %d, err=%v", query, file, got, want, err)
	}
}

func TestV2LocationArchiveDoesNotAcquireVLANOnRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	m := handoffMember(t)
	m.Projection = nil
	c := environment.NewCollection("swtele", time.Now().UTC())
	c.Devices = []environment.Member{m}
	c.Locations = []environment.Location{{DeviceKey: m.Receipt.DeviceKey(), Subject: "192.0.2.11", Kind: "arp_binding", Location: "02:00:00:00:00:01", VRF: "blue", ObservedAt: c.Started}}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	db, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DROP VIEW v3_locations; DROP TABLE location_vlans")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dst := root + "/snapshot.sqlite"
	if err := environment.Export(ctx, path, dst, false); err != nil {
		t.Fatal(err)
	}
	assertLocationCount(t, path, "SELECT count(*) FROM sqlite_schema WHERE name='v3_locations'", 0)
	assertLocationCount(t, dst, "SELECT count(*) FROM v3_locations WHERE vrf='blue' AND vlan IS NULL", 1)
	db, err = environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	assertLocationCount(t, path, "SELECT count(*) FROM v3_locations WHERE vrf='blue' AND vlan IS NULL", 1)
}
