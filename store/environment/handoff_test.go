package environment_test

import (
	"bytes"
	"database/sql"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/environment"
)

func handoffMember(t *testing.T) environment.Member {
	t.Helper()
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.1"), Platform: "nxos", Labels: map[string]string{"view": "dc"}}
	o := capture.Output{Command: "show member", RecordedAt: time.Now().UTC(), Raw: "answer"}
	cmd := cache.CommandReceipt{Command: o.Command, ObservedAt: o.RecordedAt, Source: cache.SourceCollected, Digest: o.Digest()}
	dim := cache.DimensionReceipt{Dimension: "member", Status: evidence.StatusComplete, Source: cmd.Source, ObservedAt: cmd.ObservedAt, Commands: []cache.CommandReceipt{cmd}}
	r := cache.Receipt{Device: d, Stored: true, Source: cmd.Source, Dimensions: []cache.DimensionReceipt{dim}}
	m, err := environment.AttestedMember(r, capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{o}})
	if err != nil {
		t.Fatal(err)
	}
	m.Projection = []byte(`{"domain":"private-network-observation"}`)
	return m
}

func TestProjectionHandoff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := handoffMember(t)
	key := m.Receipt.DeviceKey()
	c := environment.NewCollection("fabric", time.Now().UTC())
	c.Devices = []environment.Member{m}
	root := t.TempDir()
	path, err := environment.Path(root, "prod")
	if err != nil {
		t.Fatal(err)
	}
	db, err := environment.OpenWriter(ctx, path, "prod")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ref := environment.CollectionRef{ID: c.ID, Module: c.Module, Environment: "prod"}
	c.Devices[0].Projection = []byte("malformed")
	if err := db.Save(ctx, c); err == nil {
		t.Fatal("accepted malformed projection")
	}
	if _, err := environment.HandoffKeys(ctx, path, ref); err == nil {
		t.Fatal("member published without its projection")
	}
	c.Devices[0] = m
	for range 2 {
		if err := db.Save(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	c.Devices[0].Projection = []byte("{}")
	if err := db.Save(ctx, c); err == nil {
		t.Fatal("replaced immutable projection")
	}
	keys, err := environment.HandoffKeys(ctx, path, ref)
	if err != nil || !slices.Equal(keys, []string{key}) {
		t.Fatalf("handoff keys %v: %v", keys, err)
	}
	if err := environment.Read(ctx, path, func(view *sql.DB) error {
		payload, err := environment.ReadProjectionInView(ctx, view, ref, key)
		if err != nil || !bytes.Equal(payload, m.Projection) {
			t.Errorf("projection %q: %v", payload, err)
		}
		got, err := environment.HandoffKeysInView(ctx, view, ref)
		if err != nil || !slices.Equal(keys, got) {
			t.Errorf("mismatched in-view keys %v, err=%v", got, err)
		}
		for _, wrong := range []environment.CollectionRef{
			{ID: c.ID, Module: c.Module, Environment: "lab"},
			{ID: "missing", Module: c.Module, Environment: "prod"},
			{ID: c.ID, Module: "baseline", Environment: "prod"},
		} {
			if data, err := environment.ReadProjectionInView(ctx, view, wrong, key); data != nil || !errors.Is(err, sql.ErrNoRows) {
				t.Errorf("out of scope projection: %v", err)
			}
			if ids, err := environment.HandoffKeysInView(ctx, view, wrong); !errors.Is(err, environment.ErrReplayUnavailable) || ids != nil {
				t.Errorf("out of scope keys %v, err=%v", ids, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check := func(file string, ref environment.CollectionRef, key string, ok bool) {
		t.Helper()
		got, err := environment.LoadHandoff(ctx, file, ref, key)
		if (err == nil) != ok || ok && (!bytes.Equal(got.Projection, m.Projection) || len(got.Capture.Outputs) != 1) {
			t.Fatalf("handoff %s, expected %t, error: %v", key, ok, err)
		}
	}
	check(path, ref, key, true)
	check(path, ref, cache.DeviceKey(m.Device, "other"), false)
	for _, other := range []environment.CollectionRef{{ID: ref.ID, Module: ref.Module, Environment: "stage"}, {ID: ref.ID, Module: "wireless", Environment: "prod"}, {ID: "fabric-another", Module: ref.Module, Environment: "prod"}} {
		if keys, err := environment.HandoffKeys(ctx, path, other); err == nil || len(keys) != 0 {
			t.Fatalf("exposed members: %v", keys)
		}
		check(path, other, key, false)
	}
	for _, private := range []bool{false, true} {
		dst := filepath.Join(t.TempDir(), "export.sqlite")
		if err := environment.Export(ctx, path, dst, private); err != nil {
			t.Fatal(err)
		}
		check(dst, ref, key, private)
		if !private {
			data, err := os.ReadFile(dst)
			if err != nil || bytes.Contains(data, m.Projection) {
				t.Fatalf("public export leaks private projection: %v", err)
			}
		}
	}
	for _, stmt := range []string{"UPDATE private_members SET receipt_json=receipt_json||' '", "UPDATE private_members SET receipt_json=rtrim(receipt_json)", "UPDATE private_handoffs SET payload='{}'"} {
		if err := db.Write(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, stmt); return err }); err != nil {
			t.Fatal(err)
		}
		check(path, ref, key, stmt == "UPDATE private_members SET receipt_json=rtrim(receipt_json)")
	}
}

func TestAttestedMemberPreservesProcedureRepetition(t *testing.T) {
	t.Parallel()
	m := handoffMember(t)
	dim := m.Receipt.Dimensions[0]
	m.Receipt.Dimensions = append(m.Receipt.Dimensions, dim)
	m.Receipt.Dimensions[0].Commands = append(m.Receipt.Dimensions[0].Commands, dim.Commands[0])
	if _, err := environment.AttestedMember(m.Receipt, m.Capture); err == nil {
		t.Fatal("one observation vouched for two procedure steps")
	}
	m.Capture.Outputs = append(m.Capture.Outputs, m.Capture.Outputs[0])
	got, err := environment.AttestedMember(m.Receipt, m.Capture)
	if err != nil || len(got.Capture.Outputs) != 2 {
		t.Fatalf("lost duplicate command step: %v", err)
	}
	o := got.Capture.Outputs[0]
	if got.SourceObservation("run", []evidence.SourceRef{{Command: o.Command, Digest: o.Digest()}}) != "" {
		t.Fatal("ambiguous digest picked the first repeated command")
	}
}

func TestMatchCommandsBindsProcedureOrderAndSource(t *testing.T) {
	t.Parallel()
	m := handoffMember(t)
	next := m.Capture.Outputs[0]
	next.Raw = "later"
	cr := m.Receipt.Dimensions[0].Commands[0]
	cr.Digest = next.Digest()
	m.Capture.Outputs = append(m.Capture.Outputs, next)
	if _, err := environment.MatchCommands(m.Receipt, m.Capture); err == nil {
		t.Fatal("unattested output")
	}
	dim := &m.Receipt.Dimensions[0]
	dim.Commands = append(dim.Commands, cr)
	proofs, err := environment.MatchCommands(m.Receipt, m.Capture)
	if err != nil || len(proofs) != 2 || proofs[1] != cr {
		t.Fatalf("proofs %v error %v", proofs, err)
	}
	dim.Commands[0], dim.Commands[1] = dim.Commands[1], dim.Commands[0]
	if _, err := environment.MatchCommands(m.Receipt, m.Capture); err == nil {
		t.Fatal("reordered repetitions")
	}
	dim.Commands[0], dim.Commands[1] = dim.Commands[1], dim.Commands[0]
	cr.Source = cache.SourceReused
	m.Receipt.Dimensions = append(m.Receipt.Dimensions, cache.DimensionReceipt{Commands: []cache.CommandReceipt{cr}})
	if _, err := environment.MatchCommands(m.Receipt, m.Capture); err == nil {
		t.Fatal("ambiguous source")
	}
}

func TestObservationWindowUsesOriginalPositionsAndRejectsGaps(t *testing.T) {
	t.Parallel()
	m := handoffMember(t)
	first := m.Capture.Outputs[0]
	last := first
	last.RecordedAt = first.RecordedAt.Add(time.Minute)
	m.Capture.Outputs = []capture.Output{last, {Command: "unrelated"}, first}
	commands := []string{first.Command}
	d := m.Observations("batch", commands)
	want := []string{environment.ObservationID("batch", d.DeviceKey, 2)}
	if !d.FirstObservedAt.Equal(first.RecordedAt) || !d.ObservedAt.Equal(first.RecordedAt) || !slices.Equal(want, d.Evidence) {
		t.Fatal(d)
	}
	m.Capture.Outputs[2].RecordedAt = time.Time{}
	if gap := m.Observations("batch", commands); !gap.FirstObservedAt.IsZero() || len(gap.Evidence) != 1 {
		t.Fatal(gap)
	}
	m.Capture.Outputs[2].Failure = "timeout"
	if got := m.Observations("batch", commands); len(got.Evidence) != 0 {
		t.Fatal("superseded success", got)
	}
	if empty := m.Observations("batch", nil); len(empty.Evidence) != 0 || !empty.ObservedAt.IsZero() {
		t.Fatal(empty)
	}
}

func TestPrivateReadsCannotBeRebound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path, err := environment.Path(t.TempDir(), "prod")
	if err != nil {
		t.Fatal(err)
	}
	writer, err := environment.OpenWriter(ctx, path, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	bound := environment.WithPrivateEnvironment(ctx, "prod")
	if err := environment.Read(bound, path, func(*sql.DB) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "lab", "../prod"} {
		wrong := environment.WithPrivateEnvironment(ctx, name)
		rebound := environment.WithPrivateEnvironment(wrong, "prod")
		err := environment.Read(rebound, path, func(*sql.DB) error {
			t.Fatal("entered query after conflicting environment")
			return nil
		})
		if !errors.Is(err, environment.ErrReplayUnavailable) {
			t.Fatal(err)
		}
	}
}

func TestHandoffKeepsOnlyBoundSessionEvidence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := handoffMember(t)
	p := &m.Receipt.Dimensions[0].Commands[0]
	p.CollectionID, p.Identity = "read-a", cache.IdentityMatched
	m.Receipt.Dimensions[0].Identity = p.Identity
	m.Receipt.Identity = p.Identity
	if _, err := environment.AttestedMember(m.Receipt, m.Capture); err == nil {
		t.Fatal("receipt supplied a missing collection identity")
	}
	out := &m.Capture.Outputs[0]
	out.CollectionID, out.Identity = "read-b", cache.IdentityMatched
	if _, err := environment.MatchCommands(m.Receipt, m.Capture); err == nil {
		t.Fatal("accepted proof for another execution")
	}
	out.CollectionID = p.CollectionID
	c := environment.NewCollection("fabric", time.Now().UTC())
	c.Devices = []environment.Member{m}
	path, err := environment.Path(t.TempDir(), "prod")
	if err != nil {
		t.Fatal(err)
	}
	db, err := environment.OpenWriter(ctx, path, "prod")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	ref := environment.CollectionRef{ID: c.ID, Module: c.Module, Environment: "prod"}
	got, err := environment.LoadHandoff(ctx, path, ref, m.Receipt.DeviceKey())
	if err != nil || len(got.Capture.Outputs) != 1 || !got.Capture.Outputs[0].SameObservation(*out) || got.Receipt.Identity != p.Identity {
		t.Fatalf("private replay lost the original session: %+v %v", got, err)
	}
}
