package collection_test

import (
	"context"
	"errors"
	"testing"

	"github.com/gatework/netops/v2/collection"
	"github.com/gatework/netops/v2/device"
)

func TestSessionGuardLifetime(t *testing.T) {
	t.Parallel()
	request, done := context.WithCancel(t.Context())
	defer done()
	denied := errors.New("outside selection")
	calls := 0
	request = collection.WithTargetGuard(request, func(ds []device.Device) error {
		if ds[0].ID != "ac" {
			return denied
		}
		return nil
	})
	request = collection.WithTargetGuard(request, func([]device.Device) error { calls++; return nil })
	session, stop := context.WithCancel(context.WithoutCancel(request))
	defer stop()
	done()
	targets := []device.Device{{ID: "ac"}}
	if err := collection.ValidateTargets(request, targets); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := collection.ValidateTargets(session, targets); err != nil || calls != 1 {
		t.Fatal(err, calls)
	}
	if err := collection.ValidateTargets(session, []device.Device{{ID: "other"}}); !errors.Is(err, denied) || calls != 1 {
		t.Fatal(err, calls)
	}
	if err := collection.ValidateTargets(session, nil); err == nil {
		t.Fatal("empty selection accepted")
	}
	stop()
	if err := collection.ValidateTargets(session, targets); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal(err, calls)
	}
}
