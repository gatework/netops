CREATE TABLE attempts (
    id TEXT PRIMARY KEY,
    plan_digest TEXT NOT NULL
) WITHOUT ROWID;

-- The root journal holds standalone operations and tool-wide receipts.
INSERT INTO attempts VALUES ('','');

CREATE TABLE plans (
    attempt TEXT REFERENCES attempts,
    plan TEXT NOT NULL,
    digest TEXT NOT NULL,
    body BLOB NOT NULL,
    PRIMARY KEY (attempt,plan)
) WITHOUT ROWID;

CREATE TABLE approvals (
    attempt TEXT NOT NULL,
    plan TEXT NOT NULL,
    actor TEXT NOT NULL,
    body BLOB NOT NULL,
    checksum TEXT NOT NULL,
    FOREIGN KEY (attempt,plan) REFERENCES plans,
    UNIQUE (attempt,plan,actor)
);

CREATE TABLE set_approvals (
    attempt TEXT NOT NULL REFERENCES attempts,
    digest TEXT NOT NULL,
    actor TEXT NOT NULL,
    members BLOB NOT NULL,
    body BLOB NOT NULL,
    checksum TEXT NOT NULL,
    UNIQUE (attempt,digest,actor)
);

CREATE TABLE executions (
    attempt TEXT REFERENCES attempts,
    plan TEXT NOT NULL,
    device TEXT NOT NULL,
    body BLOB NOT NULL,
    PRIMARY KEY (attempt,plan,device)
) WITHOUT ROWID;

-- Remember compact transition identities so a repeated write cannot move a
-- device back to a previously committed intent. Only final states and review
-- decisions carry a public audit entry.
CREATE TABLE events (
    sequence INTEGER PRIMARY KEY,
    attempt TEXT NOT NULL REFERENCES attempts,
    kind TEXT NOT NULL,
    plan TEXT NOT NULL,
    device TEXT NOT NULL,
    identity TEXT NOT NULL,
    run TEXT NOT NULL,
    audit BLOB,
    UNIQUE (attempt,kind,plan,device,identity)
);
CREATE INDEX execution_order ON events(attempt,plan,device,sequence) WHERE kind='execute';
CREATE INDEX execution_run ON events(attempt,plan,device,run) WHERE kind='execute';
CREATE INDEX audit_order ON events(attempt,sequence) WHERE audit IS NOT NULL;
PRAGMA application_id=0x474a4e4c;
PRAGMA user_version=2;
