CREATE TABLE IF NOT EXISTS private_transcripts (
 stream INTEGER PRIMARY KEY, module TEXT NOT NULL, session_id TEXT NOT NULL, label TEXT NOT NULL,
 format TEXT NOT NULL, started_at TEXT NOT NULL, sha256 TEXT,
 UNIQUE(module, session_id, started_at, format)
);
CREATE TABLE IF NOT EXISTS private_transcript_chunks (
 stream INTEGER NOT NULL REFERENCES private_transcripts, sequence INTEGER NOT NULL, body BLOB NOT NULL,
 PRIMARY KEY(stream, sequence)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS private_transcript_retention ON private_transcripts(module,started_at) WHERE sha256 IS NOT NULL;
