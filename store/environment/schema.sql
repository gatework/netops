CREATE TABLE metadata (environment TEXT NOT NULL, private INTEGER NOT NULL CHECK(private IN(0,1)));
CREATE TABLE devices (
 device_key TEXT PRIMARY KEY, device_id TEXT NOT NULL, management_address TEXT NOT NULL, platform TEXT NOT NULL, view TEXT NOT NULL, name TEXT NOT NULL, site TEXT NOT NULL, role TEXT NOT NULL, vendor TEXT NOT NULL, model TEXT NOT NULL, labels TEXT NOT NULL CHECK(json_valid(labels))
) WITHOUT ROWID;
CREATE TABLE device_clock (device_key TEXT PRIMARY KEY REFERENCES devices, observed_at TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE collections (collection_id TEXT PRIMARY KEY, module TEXT NOT NULL, started_at TEXT NOT NULL, finished_at TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE members (
 collection_id TEXT REFERENCES collections, device_key TEXT REFERENCES devices, source TEXT NOT NULL, failure TEXT NOT NULL,
 PRIMARY KEY(collection_id,device_key)
) WITHOUT ROWID;
CREATE INDEX members_device ON members(device_key,collection_id);
CREATE TABLE coverage (collection_id TEXT,device_key TEXT,dimension TEXT,status TEXT NOT NULL,source TEXT NOT NULL,observed_at TEXT NOT NULL, FOREIGN KEY(collection_id,device_key) REFERENCES members, PRIMARY KEY(collection_id,device_key,dimension)) WITHOUT ROWID;
CREATE TABLE observations (
 observation_id TEXT PRIMARY KEY, collection_id TEXT NOT NULL, device_key TEXT NOT NULL,
 sequence INTEGER NOT NULL, command_sha256 TEXT NOT NULL, observed_at TEXT NOT NULL, status TEXT NOT NULL, body_sha256 TEXT NOT NULL, bytes INTEGER NOT NULL,
 FOREIGN KEY(collection_id,device_key) REFERENCES members,
 UNIQUE(collection_id,device_key,sequence), UNIQUE(collection_id,device_key,observation_id)
);
CREATE INDEX observation_device ON observations(device_key, observed_at);
CREATE TABLE bodies (digest TEXT PRIMARY KEY, body BLOB NOT NULL) WITHOUT ROWID;
CREATE TABLE private_outputs (
 observation_id TEXT PRIMARY KEY REFERENCES observations, digest TEXT NOT NULL REFERENCES bodies,
 command TEXT NOT NULL, prompt TEXT NOT NULL, prompt_before TEXT, prompt_after TEXT,
 duration_ns INTEGER NOT NULL, failure TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE private_members (
 collection_id TEXT, device_key TEXT, device_json TEXT NOT NULL, receipt_json TEXT NOT NULL, prompt TEXT NOT NULL, witness_sha256 TEXT NOT NULL,
 FOREIGN KEY(collection_id,device_key) REFERENCES members, PRIMARY KEY(collection_id,device_key)
) WITHOUT ROWID;
CREATE TABLE collection_hash (collection_id TEXT PRIMARY KEY REFERENCES collections, digest TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE locations (
 collection_id TEXT NOT NULL REFERENCES collections, device_key TEXT NOT NULL REFERENCES devices, observation_id TEXT REFERENCES observations,
 subject TEXT NOT NULL, kind TEXT NOT NULL, location TEXT NOT NULL, observed_at TEXT NOT NULL, FOREIGN KEY(collection_id,device_key) REFERENCES members, FOREIGN KEY(collection_id,device_key,observation_id) REFERENCES observations(collection_id,device_key,observation_id)
);
CREATE INDEX location_subject ON locations(subject,observed_at);
CREATE TABLE findings (
 collection_id TEXT NOT NULL REFERENCES collections, device_key TEXT NOT NULL REFERENCES devices, observation_id TEXT REFERENCES observations,
 rule TEXT NOT NULL, severity TEXT NOT NULL, status TEXT NOT NULL, FOREIGN KEY(collection_id,device_key) REFERENCES members, FOREIGN KEY(collection_id,device_key,observation_id) REFERENCES observations(collection_id,device_key,observation_id)
);
CREATE TABLE plans (plan_id TEXT PRIMARY KEY, module TEXT NOT NULL, status TEXT NOT NULL, created_at TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE attempts (attempt_id TEXT PRIMARY KEY, plan_id TEXT NOT NULL REFERENCES plans, status TEXT NOT NULL, observed_at TEXT NOT NULL) WITHOUT ROWID;
CREATE VIEW v1_devices AS SELECT device_key,device_id,management_address,platform,view,name,site,role,vendor,model,labels FROM devices;
CREATE VIEW v1_collections AS SELECT collection_id,module,started_at,finished_at FROM collections;
CREATE VIEW v1_members AS SELECT collection_id,device_key,source,failure FROM members;
CREATE VIEW v1_observations AS SELECT observation_id,collection_id,device_key,sequence,command_sha256,observed_at,status,body_sha256,bytes FROM observations;
CREATE VIEW v1_locations AS SELECT collection_id,device_key,observation_id,subject,kind,location,observed_at FROM locations;
CREATE VIEW v1_findings AS SELECT collection_id,device_key,observation_id,rule,severity,status FROM findings;
CREATE VIEW v1_plans AS SELECT plan_id,module,status,created_at FROM plans;
CREATE VIEW v1_attempts AS SELECT attempt_id,plan_id,status,observed_at FROM attempts;
CREATE VIEW v1_coverage AS SELECT collection_id,device_key,dimension,status,source,observed_at FROM coverage;
CREATE TABLE public_projections (view_name TEXT PRIMARY KEY, fields TEXT NOT NULL) WITHOUT ROWID;
