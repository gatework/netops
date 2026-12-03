package environment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"time"
)

//go:embed transcript_schema.sql
var transcriptSchema string

// Transcript identifies one encoded private session stream. A session may
// produce multiple formats; the caller delivers already-redacted bytes.
type Transcript struct {
	Started                        time.Time
	Module, Session, Label, Format string
}

func (m Transcript) valid() bool {
	return validName.MatchString(m.Module) && m.Session != "" && !m.Started.IsZero() &&
		(m.Format == "log" || m.Format == "cast" || m.Format == "jsonl")
}

// TranscriptSink opens private session streams lazily in the environment database.
// A crash leaves a stream with its committed chunks and a NULL final digest.
func TranscriptSink(path, name, module string, maxAge time.Duration) func(string, string, string, time.Time) (io.WriteCloser, error) {
	return func(session, label, format string, started time.Time) (io.WriteCloser, error) {
		m := Transcript{Module: module, Session: session, Label: label, Format: format, Started: started}
		if !m.valid() {
			return nil, errors.New("environment: invalid transcript identity")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		db, err := OpenWriter(ctx, path, name)
		if err != nil {
			return nil, err
		}
		var id int64
		err = db.Write(ctx, func(tx *sql.Tx) error {
			if maxAge > 0 {
				if err := pruneTranscripts(ctx, tx, module, started.Add(-maxAge)); err != nil {
					return err
				}
			}
			var e error
			id, e = insertTranscript(ctx, tx, m)
			return e
		})
		if err != nil {
			return nil, errors.Join(err, db.Close())
		}
		return &transcriptWriter{db: db, id: id, hash: sha256.New()}, nil
	}
}

// Match the recorder's day-based retention. A day must have ended strictly
// before the cutoff. Leave open or interrupted streams available for recovery.
func pruneTranscripts(ctx context.Context, tx *sql.Tx, module string, cutoff time.Time) error {
	d := cutoff.Add(-time.Nanosecond)
	day := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, d.Location())
	const expired = "module=? AND started_at<? AND sha256 IS NOT NULL"
	if _, err := tx.ExecContext(ctx, "DELETE FROM private_transcript_chunks WHERE stream IN (SELECT stream FROM private_transcripts WHERE "+expired+")", module, utc(day)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM private_transcripts WHERE "+expired, module, utc(day))
	return err
}

func insertTranscript(ctx context.Context, tx *sql.Tx, m Transcript) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, "INSERT INTO private_transcripts(module,session_id,label,format,started_at) VALUES(?,?,?,?,?) RETURNING stream",
		m.Module, m.Session, m.Label, m.Format, utc(m.Started)).Scan(&id)
	return id, err
}

type transcriptWriter struct {
	db           *DB
	hash         hash.Hash
	err          error
	id, sequence int64
}

func (w *transcriptWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.db == nil {
		return 0, io.ErrClosedPipe
	}
	if len(p) == 0 {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := w.db.db.ExecContext(ctx, "INSERT INTO private_transcript_chunks VALUES(?,?,?)", w.id, w.sequence, p); err != nil {
		w.err = fmt.Errorf("environment: write transcript: %w", err)
		return 0, w.err
	}
	w.sequence++
	return w.hash.Write(p)
}

func (w *transcriptWriter) Close() error {
	if w.db == nil {
		return w.err
	}
	if w.err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, w.err = w.db.db.ExecContext(ctx, "UPDATE private_transcripts SET sha256=? WHERE stream=?", hex.EncodeToString(w.hash.Sum(nil)), w.id)
	}
	w.err = errors.Join(w.err, w.db.Close())
	w.db = nil
	return w.err
}

// ImportTranscript imports an immutable existing stream atomically. Repeating
// an import verifies its label and digest without duplicating stored content.
func (s *DB) ImportTranscript(ctx context.Context, m Transcript, source io.Reader) error {
	if !m.valid() || source == nil {
		return errors.New("environment: invalid transcript")
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		var existing sql.NullString
		var label string
		err := tx.QueryRowContext(ctx, "SELECT sha256,label FROM private_transcripts WHERE module=? AND session_id=? AND started_at=? AND format=?", m.Module, m.Session, utc(m.Started), m.Format).Scan(&existing, &label)
		hash := sha256.New()
		if err == nil {
			if !existing.Valid || label != m.Label {
				return errors.New("environment: conflicting transcript identity")
			}
			if _, err = io.Copy(hash, source); err != nil {
				return err
			}
			if existing.String != hex.EncodeToString(hash.Sum(nil)) {
				return errors.New("environment: conflicting transcript contents")
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		id, err := insertTranscript(ctx, tx, m)
		if err != nil {
			return err
		}
		return loadTranscript(ctx, tx, id, source)
	})
}

func loadTranscript(ctx context.Context, tx *sql.Tx, id int64, source io.Reader) error {
	hash := sha256.New()
	buf := make([]byte, 64<<10)
	for seq := 0; ; seq++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := io.ReadFull(source, buf)
		if n > 0 {
			if _, err := tx.ExecContext(ctx, "INSERT INTO private_transcript_chunks VALUES(?,?,?)", id, seq, buf[:n]); err != nil {
				return err
			}
			_, _ = hash.Write(buf[:n])
		}
		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	_, err := tx.ExecContext(ctx, "UPDATE private_transcripts SET sha256=? WHERE stream=?", hex.EncodeToString(hash.Sum(nil)), id)
	return err
}
