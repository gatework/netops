package collection_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	nboot "github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/collection"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/archive"
	"github.com/gatework/netops/v2/store/backup"
	"github.com/gatework/netops/v2/store/environment"
)

func ExampleOpenConfigurations() {
	ctx := context.Background()
	profile := nboot.Environment{Inventory: "testdata/devices.yml", CacheDir: "testdata/cache", ConfigTTL: time.Hour}
	configs, err := collection.OpenConfigurations(ctx, nboot.Env{}, profile, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, d := range configs.Inventory().All() {
		_, err := configs.Read(ctx, d, cache.ModeOffline)
		if errors.Is(err, archive.ErrNotFound) {
			fmt.Println(d.ID, "has no archived configuration")
		}
	}
	// Output: d1 has no archived configuration
}

func TestOfflineConfigurationReadsVerifiedEnvironment(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	env := nboot.Env{Home: root}
	profile := nboot.Environment{Name: "campus", Inventory: filepath.Join(root, "devices.yml"), CacheDir: filepath.Join(root, "legacy"), ConfigTTL: time.Hour}
	if err := os.WriteFile(profile.Inventory, []byte("devices:\n- {id: fw1, mgmt: 192.0.2.4, platform: test}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configs, err := collection.OpenConfigurations(ctx, env, profile, nil)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := configs.Inventory().ByAddr(netip.MustParseAddr("192.0.2.4"))
	if !ok {
		t.Fatal("fixture device missing")
	}
	batch, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = backup.Begin(ctx, batch, []device.Device{d}); err != nil {
		t.Fatal(err)
	}
	first := time.Now().UTC().Add(-time.Hour)
	raw := "hostname fw1\r\n"
	row, err := backup.Save(ctx, batch, d, []byte(raw), first, cache.SourceCollected)
	if err != nil {
		t.Fatal(err)
	}
	row.SessionIdentity, row.CollectionID = cache.IdentityMatched, "physical"
	if err = backup.Finish(ctx, batch, []backup.FileReceipt{row}); err != nil {
		t.Fatal(err)
	}
	if _, err = environment.PublishBackup(ctx, env.DataRoot(), profile.Name, "firemon", batch.Root(), first, first); err != nil {
		t.Fatal(err)
	}
	obs, err := configs.Read(ctx, d, cache.ModeOffline)
	if err != nil || obs.Text != raw || !obs.RecordedAt.Equal(first) || !obs.Cached || obs.Receipt.Source != cache.SourceStored {
		t.Fatalf("unexpected environment observation: %v %+v", err, obs)
	}
	if !obs.Reusable(time.Now(), 2*time.Hour) || obs.Proof().CollectionID != "physical" {
		t.Fatal("environment lost verified session")
	}
	rejected := backup.FileReceipt{Selection: backup.Target(d), SessionIdentity: cache.IdentityMismatch, CollectionID: "other", Status: "failed", Source: cache.SourceUnavailable}
	if err = backup.Finish(ctx, batch, []backup.FileReceipt{rejected}); err != nil {
		t.Fatal(err)
	}
	if _, err = environment.PublishBackup(ctx, env.DataRoot(), profile.Name, "baseline", batch.Root(), first.Add(time.Minute), first.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	obs, err = configs.Read(ctx, d, cache.ModeOffline)
	if err != nil || obs.Text != raw || obs.Reusable(time.Now(), 2*time.Hour) || obs.Attempt == nil || !obs.Attempt.Failed() || obs.Attempt.Receipt.Identity != cache.IdentityMismatch {
		t.Fatalf("last failure did not block reuse of previous configuration: %+v, %v", obs, err)
	}
	if _, err = os.Stat(profile.CacheDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("offline read created legacy storage: %v", err)
	}
	other := d.Clone()
	other.Labels = map[string]string{"view": "wrong"}
	if _, err = configs.Read(ctx, other, cache.ModeOffline); err == nil {
		t.Fatal("crossed configuration view")
	}
	legacy, err := archive.Open(filepath.Join(profile.CacheDir, "configurations"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Observe(ctx, d, "", cache.ModeLive, time.Hour, func(context.Context) (string, error) { return "newer", nil })
	if err != nil {
		t.Fatal(err)
	}
	obs, err = configs.Read(ctx, d, cache.ModeOffline)
	if err != nil || obs.Text != "newer" {
		t.Fatalf("hid newer legacy observation: %v", err)
	}
}
