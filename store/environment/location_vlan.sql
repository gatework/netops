-- Earlier collectors insert positional values into both locations tables.
-- Keep their column counts and join VLAN by the exact observation row.
CREATE TABLE IF NOT EXISTS location_vlans (
 location_id INTEGER PRIMARY KEY REFERENCES scoped_locations(location_id) ON UPDATE CASCADE ON DELETE CASCADE,
 vlan INTEGER NOT NULL CHECK(vlan BETWEEN 1 AND 4094)
);
CREATE VIEW IF NOT EXISTS v3_locations AS
 SELECT collection_id,device_key,observation_id,subject,kind,location,observed_at,
        NULL AS region,NULL AS vrf,NULL AS vni,NULL AS vlan FROM locations
 UNION ALL
 SELECT collection_id,device_key,observation_id,subject,kind,location,observed_at,region,vrf,vni,vlan
 FROM scoped_locations LEFT JOIN location_vlans USING(location_id);
