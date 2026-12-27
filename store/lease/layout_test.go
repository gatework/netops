package lease_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/lease"
	filelease "github.com/gatework/netops/v2/store/lease"
)

func TestLayoutSharesDeviceLeaseAcrossEnvironments(t *testing.T) {
	root := t.TempDir()
	makeManager := func(app, name string) *lease.Manager {
		e := bootstrap.Env{App: app, Home: t.TempDir(), Environ: map[string]string{"GATEWORK_HOME": root, "GATEWORK_ENVIRONMENT": name}}
		base := e.SharedDir(bootstrap.LeaseArea)
		if base != filepath.Join(root, "shared") {
			t.Fatal(base)
		}
		s, err := filelease.Open(base)
		if err != nil {
			t.Fatal(err)
		}
		return lease.NewManager(s, nil)
	}
	a := makeManager("netops", "lab")
	b := makeManager("wireless", "stage")
	_, err := a.Acquire(t.Context(), []string{"same-device"}, lease.Holder{Tool: "netops"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Acquire(t.Context(), []string{"same-device"}, lease.Holder{Tool: "wireless"}, time.Minute)
	if !errors.Is(err, lease.ErrHeld) {
		t.Fatalf("expected ErrHeld, got %v", err)
	}
}
