-- Keep the seven-column table writable by earlier v2 collectors.
-- A single observation can publish the same endpoint in several VRFs.
CREATE TABLE IF NOT EXISTS scoped_locations (
 location_id INTEGER PRIMARY KEY,
 collection_id TEXT NOT NULL, device_key TEXT NOT NULL, observation_id TEXT,
 subject TEXT NOT NULL, kind TEXT NOT NULL, location TEXT NOT NULL, observed_at TEXT NOT NULL,
 region TEXT, vrf TEXT, vni INTEGER CHECK(vni BETWEEN 1 AND 16777215),
 FOREIGN KEY(collection_id,device_key) REFERENCES members ON DELETE CASCADE,
 FOREIGN KEY(collection_id,device_key,observation_id) REFERENCES observations(collection_id,device_key,observation_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS scoped_location_subject ON scoped_locations(subject COLLATE NOCASE,observed_at);
CREATE INDEX IF NOT EXISTS scoped_location_source ON scoped_locations(collection_id,device_key,observation_id);

DROP VIEW v1_locations;
CREATE VIEW v1_locations AS
 SELECT collection_id,device_key,observation_id,subject,kind,location,observed_at FROM locations
 UNION ALL
 SELECT collection_id,device_key,observation_id,subject,kind,location,observed_at FROM scoped_locations;
CREATE VIEW v2_locations AS
 SELECT collection_id,device_key,observation_id,subject,kind,location,observed_at,NULL AS region,NULL AS vrf,NULL AS vni FROM locations
 UNION ALL
 SELECT collection_id,device_key,observation_id,subject,kind,location,observed_at,region,vrf,vni FROM scoped_locations;
