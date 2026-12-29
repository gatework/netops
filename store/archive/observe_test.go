package archive_test

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/archive"
)

func TestObserveEnvironmentIsolation(t *testing.T) {
	root := t.TempDir()
	dev := device.Device{Mgmt: netip.MustParseAddr("192.0.2.10"), Platform: "cisco_nxos"}
	for _, name := range []string{"campus", "lab"} {
		a, err := archive.Open(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Observe(t.Context(), dev, "", cache.ModeOffline, time.Hour, nil); !errors.Is(err, archive.ErrNotFound) {
			t.Fatal(err)
		}
		_, err = a.Observe(t.Context(), dev, "", cache.ModeLive, time.Hour, func(context.Context) (string, error) { return name, nil })
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"campus", "lab"} {
		a, err := archive.Open(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		seen, err := a.Observe(t.Context(), dev, "", cache.ModeOffline, time.Hour, nil)
		if err != nil || !seen.Cached || seen.Text != name {
			t.Fatalf("%s: %+v %v", name, seen, err)
		}
	}
}

func TestObserveSessionKeepsVerifiedConfiguration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		mode       cache.Mode
		closeFails bool
		storeFails bool
	}{
		{"live close", cache.ModeLive, true, false},
		{"auto close", cache.ModeAuto, true, false},
		{"live storage", cache.ModeLive, false, true},
		{"auto storage", cache.ModeAuto, false, true},
		{"live close and storage", cache.ModeLive, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, a, d := sessionArchive(t)
			ctx := t.Context()
			at := time.Now().UTC().Add(-time.Hour)
			key := store.DeviceKey(d, "")
			old := config.Backup{Device: key, Text: "previous configuration", At: at.Add(-time.Hour)}
			if _, err := archive.Import(ctx, root, old, false); err != nil {
				t.Fatal(err)
			}
			current := archive.ReadResult{Text: "current configuration\n", ObservedAt: at}
			digest := evidence.DigestString(current.Text)
			var wantClose, wantStorage failure.Code
			if tc.closeFails {
				wantClose = failure.CodeClosed
				current.CloseErr = failure.New(wantClose, "private session detail")
			}
			if tc.storeFails {
				wantStorage = failure.CodeStorage
				if err := os.MkdirAll(filepath.Join(root, "objects", string(digest[:2]), string(digest)), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			reads := 0
			obs, err := a.ObserveSession(ctx, d, "", tc.mode, time.Minute, func(context.Context) (archive.ReadResult, error) {
				reads++
				return current, nil
			})
			if (err != nil) != (tc.mode == cache.ModeLive) || (obs.RefreshError != nil) != (tc.mode == cache.ModeAuto) {
				t.Fatalf("diagnostics: error %v, refresh %v", err, obs.RefreshError)
			}
			diagnostic := errors.Join(err, obs.RefreshError)
			if tc.closeFails && !errors.Is(diagnostic, current.CloseErr) || tc.storeFails && !errors.Is(diagnostic, store.ErrUnsafe) {
				t.Fatalf("lost close or storage cause: %v", diagnostic)
			}
			if reads != 1 || obs.Cached || obs.Text != current.Text || obs.Digest != digest || !obs.RecordedAt.Equal(at) {
				t.Fatalf("lost current read: reads %d, observation %+v", reads, obs)
			}
			r := obs.Receipt
			if r == nil || r.Source != cache.SourceCollected || r.CloseFailure != wantClose || r.StorageFailure != wantStorage || r.Stored == tc.storeFails ||
				obs.Attempt == nil || !reflect.DeepEqual(obs.Attempt.Receipt, r) || obs.Attempt.Failure != failure.Primary(diagnostic) {
				t.Fatalf("incorrect acquisition receipt: %+v, %+v", r, obs.Attempt)
			}
			reopened, err := archive.OpenExisting(root)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := reopened.Observe(ctx, d, "", cache.ModeOffline, time.Minute, nil)
			wantText := current.Text
			if tc.storeFails {
				wantText = old.Text
			}
			if err != nil || stored.Text != wantText || stored.Attempt == nil || stored.Attempt.Receipt == nil ||
				stored.Attempt.Receipt.CloseFailure != wantClose || stored.Attempt.Receipt.StorageFailure != wantStorage ||
				stored.Attempt.Receipt.Stored != r.Stored || !stored.Attempt.LastAttempt.Equal(obs.Attempt.LastAttempt) {
				t.Fatalf("persisted head and attempt: %+v, %v", stored, err)
			}
		})
	}
}

func TestObserveAutoRejectsFutureEvidenceAndCancellation(t *testing.T) {
	t.Parallel()
	denied := failure.New(failure.CodeAuth, "unavailable")
	for _, tc := range []struct {
		name     string
		oldAge   time.Duration
		fetchErr error
	}{
		{"future head", -time.Hour, denied},
		{"callback canceled", time.Hour, context.Canceled},
		{"coded cancellation", time.Hour, failure.New(failure.CodeCancelled, "read")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, a, d := sessionArchive(t)
			ctx := t.Context()
			key := store.DeviceKey(d, "")
			entry := config.Backup{Device: key, Text: "stored", At: time.Now().UTC().Add(-tc.oldAge)}
			if _, err := archive.Import(ctx, root, entry, false); err != nil {
				t.Fatal(err)
			}
			calls := 0
			obs, err := a.Observe(ctx, d, "", cache.ModeAuto, time.Minute, func(context.Context) (string, error) {
				calls++
				return "unverified", tc.fetchErr
			})
			if !errors.Is(err, tc.fetchErr) || calls != 1 || obs.Text != "" || obs.Cached || obs.RefreshError != nil ||
				obs.Attempt == nil || obs.Attempt.Failure != failure.Primary(tc.fetchErr) || obs.Receipt.Source != cache.SourceUnavailable {
				t.Fatalf("failed attempt used evidence: %+v, %v", obs, err)
			}
			if tc.oldAge < 0 {
				head, status, err := a.Status(ctx, key)
				if err != nil || head == nil || !head.Checked.Equal(entry.At) || status == nil || status.Failure != failure.CodeAuth {
					t.Fatalf("future head or failure receipt changed: %+v, %+v, %v", head, status, err)
				}
				return
			}
			retry, err := a.Observe(ctx, d, "", cache.ModeAuto, time.Minute, func(context.Context) (string, error) {
				calls++
				return "retry", nil
			})
			if err != nil || retry.Text != "retry" || retry.Receipt.Source != cache.SourceCollected || retry.Attempt.Failed() || calls != 2 {
				t.Fatalf("retry: %+v, %v, calls %d", retry, err, calls)
			}
		})
	}
}

func TestObserveSessionRejectsInvalidCurrentRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result archive.ReadResult
		want   failure.Code
	}{
		{"blank body", archive.ReadResult{Text: " \n\t"}, failure.CodeIncomplete},
		{"future observation", archive.ReadResult{Text: "unusable", ObservedAt: time.Now().Add(time.Hour)}, failure.CodeInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, a, d := sessionArchive(t)
			obs, err := a.ObserveSession(t.Context(), d, "", cache.ModeLive, time.Minute, func(context.Context) (archive.ReadResult, error) {
				return tc.result, nil
			})
			if failure.Primary(err) != tc.want || obs.Text != "" || obs.Digest != "" || obs.Receipt == nil ||
				obs.Receipt.Source != cache.SourceUnavailable || obs.Receipt.Stored || !obs.RecordedAt.IsZero() {
				t.Fatalf("invalid read: %+v, %v", obs, err)
			}
		})
	}
}

func TestObserveCancellationDuringFetch(t *testing.T) {
	t.Parallel()
	root, a, d := sessionArchive(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	oldAt := time.Now().UTC().Add(-time.Hour)
	entry := config.Backup{Device: store.DeviceKey(d, ""), Text: "old", At: oldAt}
	if _, err := archive.Import(ctx, root, entry, false); err != nil {
		t.Fatal(err)
	}
	obs, err := a.Observe(ctx, d, "", cache.ModeAuto, time.Minute, func(context.Context) (string, error) {
		cancel()
		return "incomplete", nil
	})
	if !errors.Is(err, context.Canceled) || obs.Text != "" || obs.Cached || obs.Attempt == nil || obs.Attempt.Failure != failure.CodeCancelled {
		t.Fatalf("caller cancellation: %+v, %v", obs, err)
	}
	head, status, err := a.Status(t.Context(), entry.Device)
	if err != nil || head == nil || !head.Checked.Equal(oldAt) || status == nil || status.Failure != failure.CodeCancelled {
		t.Fatalf("canceled attempt on disk: %+v, %+v, %v", head, status, err)
	}
}

func TestObserveSessionReportsUnpersistedAttempt(t *testing.T) {
	t.Parallel()
	root, a, d := sessionArchive(t)
	ctx := t.Context()
	old, err := a.Observe(ctx, d, "", cache.ModeLive, time.Hour, func(context.Context) (string, error) { return "old", nil })
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "devices", store.Name(store.DeviceKey(d, "")))
	current, err := a.ObserveSession(ctx, d, "", cache.ModeLive, time.Hour, func(context.Context) (archive.ReadResult, error) {
		if err := os.Rename(dir, dir+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return archive.ReadResult{Text: "new"}, nil
	})
	if failure.Primary(err) != failure.CodeStorage || current.Text != "new" || current.Attempt == nil ||
		current.Attempt.Failure != failure.CodeStorage || current.Attempt.Receipt.Stored || current.Attempt.Receipt.Source != cache.SourceCollected {
		t.Fatalf("missing current failure receipt: %+v, %v", current, err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir+".saved", dir); err != nil {
		t.Fatal(err)
	}
	reopened, err := archive.OpenExisting(root)
	if err != nil {
		t.Fatal(err)
	}
	onDisk, err := reopened.Observe(ctx, d, "", cache.ModeOffline, time.Hour, nil)
	if err != nil || onDisk.Text != old.Text || onDisk.Attempt == nil || onDisk.Attempt.Failed() || !onDisk.Attempt.LastAttempt.Equal(old.Attempt.LastAttempt) {
		t.Fatalf("uncommitted attempt reached disk: %+v, %v", onDisk, err)
	}
}

func TestObserveSessionStoresExactBytesAfterNormalizedBackup(t *testing.T) {
	t.Parallel()
	_, a, d := sessionArchive(t)
	ctx := t.Context()
	const current = "hostname router"
	entry := config.Backup{
		Device: store.DeviceKey(d, ""), Text: current + "\n! volatile trailer",
		Normalized: evidence.DigestString(current), At: time.Now().UTC().Add(-time.Hour),
	}
	if _, err := a.Put(ctx, entry); err != nil {
		t.Fatal(err)
	}
	live, err := a.ObserveSession(ctx, d, "", cache.ModeLive, time.Hour, func(context.Context) (archive.ReadResult, error) {
		return archive.ReadResult{Text: current}, nil
	})
	if err != nil || !live.Receipt.Stored || live.RecordedAt.IsZero() {
		t.Fatalf("live receipt: %+v, %v", live, err)
	}
	saved, err := a.Observe(ctx, d, "", cache.ModeOffline, time.Hour, nil)
	if err != nil || saved.Text != current || saved.Digest != live.Digest {
		t.Fatalf("stored receipt points to different bytes: %+v, %v", saved, err)
	}
}

func sessionArchive(t *testing.T) (string, *archive.Archive, device.Device) {
	t.Helper()
	root := t.TempDir()
	a, err := archive.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	return root, a, device.Device{ID: "router", Mgmt: netip.MustParseAddr("192.0.2.8"), Platform: "cisco_nxos"}
}

func TestCachedReadDuringLiveRefresh(t *testing.T) {
	a, err := archive.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := device.Device{Mgmt: netip.MustParseAddr("192.0.2.8"), Platform: "cisco_nxos"}
	old, err := a.Observe(t.Context(), d, "", cache.ModeLive, time.Hour, func(context.Context) (string, error) { return "first", nil })
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := a.Observe(t.Context(), d, "", cache.ModeLive, time.Hour, func(context.Context) (string, error) { close(started); <-release; return "second", nil })
		done <- err
	}()
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-started:
	case err := <-done:
		done <- err
		t.Fatalf("refresh failed before fetch: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for _, mode := range []cache.Mode{cache.ModeOffline, cache.ModeAuto} {
		got, err := a.Observe(ctx, d, "", mode, time.Hour, nil)
		if err != nil || !got.Cached || got.Digest != old.Digest || got.Text != old.Text || !got.RecordedAt.Equal(old.RecordedAt) {
			t.Fatalf("%s read during refresh: %+v %v", mode, got, err)
		}
	}
}

func TestVerifiedObservationRejectsConflictingBytesAtSameTime(t *testing.T) {
	t.Parallel()
	_, a, d := sessionArchive(t)
	at := time.Now().UTC().Add(-time.Minute)
	observe := func(text, id string) error {
		_, err := a.ObserveVerified(t.Context(), d, "", cache.ModeLive, time.Hour, func(context.Context) (archive.ReadResult, error) {
			return archive.ReadResult{Identity: cache.IdentityMatched, CollectionID: id, Text: text, ObservedAt: at}, nil
		})
		return err
	}
	if err := observe("original", "first"); err != nil {
		t.Fatal(err)
	}
	if err := observe("original", "repeat"); err != nil {
		t.Fatal(err)
	}
	if err := observe("different", "conflict"); err == nil {
		t.Fatal("accepted conflicting observation")
	}
	head, err := a.Head(t.Context(), store.DeviceKey(d, ""))
	if err != nil || head.Proof == nil || head.Proof.CollectionID != "repeat" || head.Version.Seq != 1 || head.Version.Digest != evidence.DigestString("original") {
		t.Fatalf("displaced earlier proof: %+v %v", head, err)
	}
}
