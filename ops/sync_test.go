package ops_test

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/parse"
	"github.com/gatework/netops/v2/store/archive"
)

func TestSyncVerifiesBaselineUnderCurrentDialect(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	a, err := archive.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	d := devices(1)[0]
	old := "hostname sw\nclock 11\n"
	doc, err := config.Parse(t.Context(), old, config.Dialect{}, parse.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	v, err := a.Put(t.Context(), config.Backup{Device: cache.DeviceKey(d, ""), Text: old,
		Normalized: doc.Digest(), At: t0})
	if err != nil {
		t.Fatal(err)
	}
	dialect := config.Dialect{Volatile: []*regexp.Regexp{regexp.MustCompile("^clock ")}}
	req := ops.CheckSyncRequest{Devices: []device.Device{d}, Dialer: &configDialer{text: "hostname sw\nclock 12\n"},
		Dialect: func(device.Device) config.Dialect { return dialect }, Versions: a}
	rep, err := ops.CheckSync(t.Context(), req)
	if err != nil || len(rep.Results) != 1 || rep.Results[0].Err != nil || rep.Results[0].Value.Status != ops.SyncInSync {
		t.Error("identical normalized bodies reported as changed after a dialect update")
	}
	dialect = config.Dialect{}
	req.Dialer = &configDialer{text: old}
	digest := string(v.Version.Digest)
	if err := os.WriteFile(filepath.Join(root, "objects", digest[:2], digest), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err = ops.CheckSync(t.Context(), req)
	if err != nil || len(rep.Results) != 1 || failure.Primary(rep.Results[0].Err) != failure.CodeStorage || rep.Results[0].Value.Status != "" {
		t.Error("matched an unreadable baseline by its index alone")
	}
}
