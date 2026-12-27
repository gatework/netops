package notify_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/event"
	"github.com/gatework/netops/v2/notify"
	"github.com/gatework/netops/v2/secret"
)

func events(t *testing.T) []event.Event {
	t.Helper()
	e, err := event.New(event.Event{Kind: event.KindChangeUncertain, Severity: assess.SeverityCritical,
		At: time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC), Device: "leaf1", Summary: "verify leaf1 by hand"})
	if err != nil {
		t.Fatal(err)
	}
	return []event.Event{e}
}

func TestWebhook(t *testing.T) {
	t.Parallel()
	key := secret.New("s3cret")
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Netops-Signature") != notify.Sign(key, body) || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var doc struct{ Events []event.Event }
		if json.Unmarshal(body, &doc) != nil || len(doc.Events) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	headers := map[string]secret.Secret{"Authorization": secret.New("Bearer tok")}
	wh, err := notify.NewWebhook(notify.WebhookOptions{URL: srv.URL, Secret: key, Client: srv.Client(),
		Headers: headers, Backoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	delete(headers, "Authorization")
	if err := wh.Deliver(t.Context(), events(t)); err != nil || calls.Load() != 2 {
		t.Errorf("delivery %v after %d calls", err, calls.Load())
	}
	bad, _ := notify.NewWebhook(notify.WebhookOptions{URL: srv.URL, Secret: secret.New("wrong"), Client: srv.Client(), Backoff: time.Millisecond})
	var se *notify.StatusError
	if err := bad.Deliver(t.Context(), events(t)); !errors.As(err, &se) || se.Code != http.StatusUnauthorized {
		t.Errorf("4xx: %v", err)
	}
	if _, err := notify.NewWebhook(notify.WebhookOptions{URL: "http://hooks.example/x"}); !errors.Is(err, notify.ErrInvalid) {
		t.Error("plain http accepted")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWebhookPreservesCancellationWithoutLeakingURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		want     error
		attempts int
	}{
		{"caller", context.Canceled, 1},
		{"per-attempt timeout", context.DeadlineExceeded, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var attempts int
				client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					attempts++
					if errors.Is(tc.want, context.Canceled) {
						cancel()
					}
					<-req.Context().Done()
					return nil, fmt.Errorf("transport-secret: %w", req.Context().Err())
				})}
				w, err := notify.NewWebhook(notify.WebhookOptions{
					URL: "https://hooks.example/url-secret", Client: client, Timeout: time.Second, Retries: 1,
				})
				if err != nil {
					t.Fatal(err)
				}
				err = w.Deliver(ctx, events(t))
				if !errors.Is(err, tc.want) || attempts != tc.attempts || strings.Contains(err.Error(), "secret") {
					t.Fatalf("attempts=%d, delivery error=%v", attempts, err)
				}
			})
		})
	}
}

func TestFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "events", "events.jsonl")
	f, err := notify.NewFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.Deliver(t.Context(), events(t)); err != nil {
			t.Fatal(err)
		}
	}
	fh, _ := os.Open(path)
	defer fh.Close()
	n := 0
	for sc := bufio.NewScanner(fh); sc.Scan(); n++ {
		var e event.Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil || e.Device != "leaf1" {
			t.Fatalf("line %d: %v", n, err)
		}
	}
	if info, _ := os.Stat(path); n != 2 || info.Mode().Perm() != 0o600 {
		t.Errorf("%d lines, mode %v", n, info.Mode())
	}
	var b strings.Builder
	_ = notify.Writer{W: &b}.Deliver(t.Context(), events(t))
	if !strings.Contains(b.String(), "change.uncertain") {
		t.Error(b.String())
	}
}

func ExampleSign() {
	sig := notify.Sign(secret.New("k"), []byte(`{"events":[]}`))
	fmt.Println(strings.HasPrefix(sig, "sha256="), len(sig))
	// Output: true 71
}

func TestWebhookRejectsRedirects(t *testing.T) {
	t.Parallel()
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {"http://elsewhere.invalid/"}}, Body: http.NoBody, Request: r}, nil
	})}
	w, err := notify.NewWebhook(notify.WebhookOptions{URL: "https://test.invalid/", Client: client, Headers: map[string]secret.Secret{"X-Key": secret.New("marker")}})
	if err != nil {
		t.Fatal(err)
	}
	var se *notify.StatusError
	if err := w.Deliver(t.Context(), events(t)); !errors.As(err, &se) || se.Code != http.StatusTemporaryRedirect || calls != 1 || client.CheckRedirect != nil {
		t.Fatalf("calls=%d, error=%v", calls, err)
	}
}
