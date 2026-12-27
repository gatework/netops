package cachecmd_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/cli/cachecmd"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestSnapshotShowChecksBodiesAndMissingEvidence(t *testing.T) {
	t.Parallel()
	env := t.TempDir()
	edge := device.Device{ID: "edge", Name: "edge", Mgmt: netip.MustParseAddr("192.0.2.1"), Platform: "switch"}
	absent := device.Device{ID: "other", Mgmt: netip.MustParseAddr("192.0.2.2"), Platform: "switch"}
	inv, _ := device.New([]device.Device{edge, absent})
	scope := cachecmd.Scope{Profile: bootstrap.Environment{Name: "lab", CacheDir: filepath.Join(env, "cache")}, Members: inv}
	run := func(args ...string) (string, error) {
		t.Helper()
		root := &cobra.Command{Use: "tool", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().Bool("json", false, "")
		resolve := func(*cobra.Command) (cachecmd.Scope, error) { return scope, nil }
		root.AddCommand(cachecmd.Snapshots(resolve), cachecmd.Command(resolve))
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(args)
		err := root.ExecuteContext(t.Context())
		return out.String(), err
	}
	for _, args := range [][]string{{"snapshot", "--help"}, {"snapshot", "list"}, {"cache", "status"}} {
		if _, err := run(args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := run("snapshot", "show", strings.Repeat("a", 64)); !errors.Is(err, cli.ErrNoData) {
		t.Fatalf("unexpected absent set error: %v", err)
	}
	if entries, err := os.ReadDir(env); err != nil || len(entries) != 0 {
		t.Fatalf("read-only commands created state: %v, %v", entries, err)
	}
	src := t.TempDir()
	const name = "edge-192.0.2.1.txt"
	const body = "private-body-123"
	if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	_, set, err := snapshot.ImportSet(t.Context(), scope.Profile.CacheDir, "lab", inv, src, false)
	if err == nil || set == nil {
		t.Fatal("expected recorded missing inventory member")
	}
	check := func(want string, damaged bool) {
		t.Helper()
		out, err := run("snapshot", "show", set.ID, "--json")
		if (err != nil) != damaged || damaged && !errors.Is(err, cli.ErrNoData) || strings.Contains(out, "private-") {
			t.Fatalf("show error %v, result %s", err, out)
		}
		var doc struct {
			Result struct {
				Members []struct {
					Device            device.Device
					Status, Integrity string
				}
			}
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || len(doc.Result.Members) != 2 {
			t.Fatalf("invalid report: %s", out)
		}
		first, second := doc.Result.Members[0], doc.Result.Members[1]
		if first.Device.ID != edge.ID || first.Status != "available" || first.Integrity != want ||
			second.Device.ID != absent.ID || second.Status != "missing" || second.Integrity != "unavailable" {
			t.Fatalf("wrong integrity report: %+v", doc.Result)
		}
		text, textErr := run("snapshot", "show", set.ID)
		if (textErr != nil) != damaged || !strings.Contains(text, want) || !strings.Contains(text, "missing") {
			t.Fatalf("inconsistent terminal report: %s, %v", text, textErr)
		}
	}
	check("verified", false)
	file := filepath.Join(set.ConfigDir(), name)
	if err := os.WriteFile(file, []byte("private-body-124"), 0600); err != nil {
		t.Fatal(err)
	}
	check("corrupt", true)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	check("missing", true)
}
