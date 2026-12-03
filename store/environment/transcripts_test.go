package environment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTranscriptImportAndPublication(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	start := time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)
	sink := TranscriptSink(path, "lab", "wireless", 7*24*time.Hour)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("eagerly initialized the store: %v", err)
	}
	out, err := sink("first", "controller", "log", start)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("public redacted transcript fixture\n", 3000)
	if _, err = out.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenWriter(t.Context(), path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := Transcript{Started: start, Module: "wireless", Session: "first", Label: "controller", Format: "log"}
	if err := s.ImportTranscript(t.Context(), m, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if err := s.ImportTranscript(t.Context(), m, strings.NewReader("different")); err == nil {
		t.Fatal("accepted conflicting history")
	}
	m.Session = "archived"
	if err := s.ImportTranscript(t.Context(), m, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	read := func(path string, f func(*sql.DB) error) {
		t.Helper()
		if err := Read(t.Context(), path, f); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	read(path, func(db *sql.DB) error {
		var count int
		err := db.QueryRowContext(ctx, "SELECT count(*) FROM private_transcripts WHERE sha256=?", hex.EncodeToString(sum[:])).Scan(&count)
		if err == nil && count != 2 {
			t.Fatalf("verified streams %d", count)
		}
		return err
	})
	export := filepath.Join(t.TempDir(), "share.sqlite")
	if err = Export(ctx, path, export, false); err != nil {
		t.Fatal(err)
	}
	read(export, func(db *sql.DB) error { return checkExportedTranscripts(ctx, t, db) })
	out, err = sink("later", "controller", "log", start.AddDate(0, 0, 9))
	if err != nil {
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
	read(path, func(db *sql.DB) error {
		var n int
		err := db.QueryRowContext(ctx, "SELECT count(*) FROM private_transcript_chunks").Scan(&n)
		if err == nil && n != 0 {
			t.Fatal("expired transcript chunks were retained")
		}
		return err
	})
}

func checkExportedTranscripts(ctx context.Context, t *testing.T, db *sql.DB) error {
	t.Helper()
	var count int
	err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name LIKE 'private_transcript%'").Scan(&count)
	// An export may install an empty copy of the public schema alongside its views.
	if err == nil && count > 0 {
		err = db.QueryRowContext(ctx, "SELECT count(*) FROM private_transcript_chunks").Scan(&count)
	}
	if err == nil && count != 0 {
		t.Fatal("export contains private session recordings")
	}
	return err
}
