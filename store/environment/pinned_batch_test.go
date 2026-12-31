package environment_test

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/environment"
)

func TestPinnedBatchMatchesIndividualReplay(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"empty": "", "binary": "\x00\xff\n\r\x80\x00", "large": strings.Repeat("a\x00中", 32768),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, root := t.Context(), t.TempDir()
			m := handoffMember(t)
			m.Projection = nil
			out := &m.Capture.Outputs[0]
			out.Raw = raw
			m.Receipt.Dimensions[0].Commands[0].Digest = out.Digest()
			ref := environment.CollectionRef{Environment: "lab", Module: "test", ID: "pinned"}
			path, err := environment.Path(root, ref.Environment)
			if err != nil {
				t.Fatal(err)
			}
			w, err := environment.OpenWriter(ctx, path, ref.Environment)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			if err := w.Save(ctx, environment.Collection{ID: ref.ID, Module: ref.Module, Devices: []environment.Member{m}}); err != nil {
				t.Fatal(err)
			}
			key := m.Receipt.DeviceKey()
			want, err := environment.PinnedMember(ctx, path, ref, key)
			if err != nil {
				t.Fatal(err)
			}
			replay := func() (got environment.VerifiedMember, err error) {
				err = environment.Read(ctx, path, func(db *sql.DB) error {
					batch, err := environment.OpenPinnedBatch(ctx, db, ref)
					if err != nil {
						return err
					}
					defer batch.Close()
					got, err = batch.Member(ctx, key)
					return err
				})
				return got, err
			}
			got, err := replay()
			if err != nil || !reflect.DeepEqual(got, want) || got.Capture.Outputs[0].Raw != raw {
				t.Fatalf("pinned replay mismatch: %v", err)
			}
			if err := w.Write(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, "UPDATE bodies SET body=x'414243'")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if got, err := replay(); err == nil || len(got.Capture.Outputs) != 0 || len(got.Proofs) != 0 {
				t.Fatal("corrupt body accepted")
			}
		})
	}
}

func TestPinnedBatchUnavailableOutput(t *testing.T) {
	t.Parallel()
	ctx, root := t.Context(), t.TempDir()
	d := handoffMember(t).Device
	rc := cache.Receipt{Device: d, Source: cache.SourceUnavailable, Failure: failure.CodeTimeout, Dimensions: []cache.DimensionReceipt{cache.SummarizeCommands("member", []cache.CommandReceipt{{Command: "show member", Source: cache.SourceUnavailable}})}}
	c := environment.Collection{Module: "fabric", ID: "audit", Devices: []environment.Member{{Device: d, Receipt: rc}}}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	v, err := environment.PinnedMember(ctx, path, environment.CollectionRef{Environment: "lab", Module: "fabric", ID: "audit"}, rc.DeviceKey())
	if err != nil {
		t.Fatal(err)
	}
	if v.Capture.Outputs != nil {
		t.Fatal("an unobserved response must retain the nil output list")
	}
}
