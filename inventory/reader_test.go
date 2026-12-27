package inventory_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gatework/netops/v2/inventory"
)

func TestFileReaderBindsContentAndRejectsInvalidReplacements(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "devices.yml")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var r inventory.FileReader
	valid, _, _ := strings.Cut(file, "  - {name: AC3")
	write(valid)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	first, err := r.ReadFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			v, err := r.ReadFile(t.Context(), path)
			if err != nil || v != first {
				t.Errorf("unchanged content was not reused: %v", err)
				return
			}
			v.All()[0].Labels["tier"] = "mutated"
		})
	}
	wg.Wait()
	if d, ok := first.Lookup("ac1"); !ok || d.Labels["tier"] != "prod" {
		t.Fatal("shared mutable inventory")
	}
	write(strings.ReplaceAll(valid, "ac1", "ac9"))
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	changed, err := r.ReadFile(t.Context(), path)
	if err != nil || changed == first {
		t.Fatal("same-size replacement not observed", err)
	}
	if _, ok := changed.Lookup("ac9"); !ok {
		t.Fatal("wrong device")
	}
	write("devices: [")
	if v, err := r.ReadFile(t.Context(), path); err == nil || v != nil {
		t.Fatal("invalid inventory reused cached entry")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if v, err := r.ReadFile(t.Context(), path); !errors.Is(err, os.ErrNotExist) || v != nil {
		t.Fatal("removed inventory reused cached entry")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.ReadFile(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
