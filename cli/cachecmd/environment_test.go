package cachecmd_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/cli/cachecmd"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/archive"
	"github.com/gatework/netops/v2/store/backup"
	"github.com/gatework/netops/v2/store/environment"
)

func TestStatusUsesSameVerifiedConfigurationAsOfflineRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	env := bootstrap.Env{Home: root}
	profile := bootstrap.Environment{Name: "lab", CacheDir: filepath.Join(root, "archive"), ConfigTTL: time.Hour, Inventory: filepath.Join(root, "devices.yml")}
	if err := os.WriteFile(profile.Inventory, []byte("devices: [{id: sw, name: sw, mgmt: 192.0.2.2, platform: test, labels: {view: private-marker}}]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	scope, err := cachecmd.OpenEnvironment(ctx, env, profile, device.Selector{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := scope.Members.All()[0]
	batch, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = backup.Begin(ctx, batch, []device.Device{d}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Minute)
	row, err := backup.Save(ctx, batch, d, []byte("private-marker configuration"), at, cache.SourceReused)
	if err != nil {
		t.Fatal(err)
	}
	row.SessionIdentity, row.CollectionID = cache.IdentityMatched, "physical"
	save := func(at time.Time) string {
		t.Helper()
		if err := backup.Finish(ctx, batch, []backup.FileReceipt{row}); err != nil {
			t.Fatal(err)
		}
		id, err := environment.PublishBackup(ctx, env.DataRoot(), profile.Name, "baseline", batch.Root(), at, at)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := save(at)
	row = backup.FileReceipt{Selection: backup.Target(d), SessionIdentity: cache.IdentityMismatch, CollectionID: "other", Status: "failed", Source: cache.SourceUnavailable}
	save(at.Add(time.Second))
	var doc struct{ Result cachecmd.StatusResult }
	if err := json.Unmarshal([]byte(statusOutput(t, scope, true)), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Result.Devices) != 1 {
		t.Fatal("missing row")
	}
	r := doc.Result.Devices[0]
	if r.Configuration == nil || r.Configuration.CollectionID != first || r.Configuration.Source != cache.SourceReused || r.Configuration.Version != nil || r.Configuration.Proof == nil || r.Configuration.Proof.CollectionID != "physical" || r.ConfigurationAttempt == nil || !r.ConfigurationAttempt.Failed() {
		t.Fatalf("inconsistent status: %+v", r)
	}
	if _, err := os.Stat(profile.CacheDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("status created an archive: %v", err)
	}
	// Import an independent historical body. A live refresh would record a
	// new successful attempt at wall-clock time and supersede the failure.
	imported, err := archive.Import(ctx, profile.Storage().Configurations, config.Backup{
		Device: store.DeviceKey(d, d.Labels["view"]), Text: "private-marker conflict", At: at,
	}, false)
	if err != nil || !imported {
		t.Fatalf("import: %v, %v", imported, err)
	}
	cmd := &cobra.Command{Use: "status"}
	cmd.SetContext(ctx)
	cmd.Flags().Bool("json", true, "")
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err = scope.Status(cmd); !errors.Is(err, cachecmd.ErrPartial) {
		t.Fatalf("missing conflict status: %v", err)
	}
	if strings.Contains(out.String(), "private-marker") {
		t.Fatal("status leaked labels or configuration")
	}
	doc.Result = cachecmd.StatusResult{}
	if err = json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	conflict := doc.Result.Devices[0]
	if conflict.Configuration != nil || conflict.ConfigurationAttempt == nil || !conflict.ConfigurationAttempt.Failed() || !conflict.ConfigurationAttempt.LastAttempt.Equal(r.ConfigurationAttempt.LastAttempt) || conflict.ConfigurationError != failure.CodeStorage || conflict.ConfigurationReason != "conflicting_observations" {
		t.Fatalf("conflict: %+v", conflict)
	}
}

func TestArchiveStatusOmitsFreeFormAnnotations(t *testing.T) {
	t.Parallel()
	profile := bootstrap.Environment{CacheDir: t.TempDir(), Inventory: "../../collection/testdata/devices.yml", Name: "lab", ConfigTTL: time.Hour}
	scope, err := cachecmd.OpenEnvironment(t.Context(), bootstrap.Env{}, profile, device.Selector{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := scope.Members.All()[0]
	archiveStore, err := archive.Open(profile.Storage().Configurations)
	if err != nil {
		t.Fatal(err)
	}
	text := "private-marker configuration"
	_, err = archiveStore.Put(t.Context(), config.Backup{Device: store.DeviceKey(d, d.Labels["view"]), Text: text, At: time.Now().UTC(), Normalized: evidence.DigestString(text), Source: "private-marker", Note: "private-marker"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(statusOutput(t, scope, true), `"version"`) {
		t.Fatal("missing file version")
	}
}
