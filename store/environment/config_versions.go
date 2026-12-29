package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
)

// The private index is additive to the v2 evidence schema. Each confirmation
// points at existing bytes. The first sample identifier survives rotation.
const configIndexDDL = `
CREATE TABLE IF NOT EXISTS private_config_cutoff_v2(
 collection_id TEXT PRIMARY KEY REFERENCES collections, cutoff TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE private_config_samples_v3(
 device_key TEXT NOT NULL, observed_at TEXT NOT NULL, collection_id TEXT NOT NULL,
 normalized TEXT NOT NULL, rule TEXT NOT NULL, first_at TEXT NOT NULL, version_id TEXT NOT NULL, cmd TEXT NOT NULL,
 PRIMARY KEY(device_key,observed_at,collection_id),
 FOREIGN KEY(collection_id,device_key) REFERENCES members) WITHOUT ROWID;
CREATE UNIQUE INDEX private_config_sample_run ON private_config_samples_v3(collection_id,device_key);
CREATE INDEX private_config_sample_version ON private_config_samples_v3(device_key,version_id,observed_at DESC);
`

// ConfigurationVersion describes a change without disclosing configuration text.
type ConfigurationVersion struct {
	Device     string          `json:"device"`
	DeviceKey  string          `json:"device_key"`
	Version    string          `json:"version_id"`
	Collection string          `json:"collection_id"`
	Module     string          `json:"module"`
	First      time.Time       `json:"first_observed_at"`
	Last       time.Time       `json:"last_confirmed_at"`
	Raw        evidence.Digest `json:"raw_digest"`
	Normalized evidence.Digest `json:"normalized_digest"`
	Rule       string          `json:"normalization"`
	Bytes      int64           `json:"bytes"`
}

type configSample struct {
	stamp, normalized, rule, command string
}

// The cut-off is fixed at publication. Future-dated input never silently
// becomes eligible when the system clock catches up.
func (s *configSample) eligible(cutoff string) bool {
	return s != nil && s.stamp != "" && s.stamp <= cutoff
}

const configCutoffSQL = `SELECT min(finished_at,coalesce(cutoff,finished_at))
 FROM collections LEFT JOIN private_config_cutoff_v2 USING(collection_id) WHERE collection_id=?`

func prepareConfig(ctx context.Context, m Member) *configSample {
	if m.Receipt.IdentityConflict() || m.Receipt.Identity != cache.IdentityMatched || m.Receipt.Failure != "" {
		return nil
	}
	for _, d := range m.Receipt.Dimensions {
		if (d.Dimension != "configuration" && d.Dimension != "config") || d.Identity != cache.IdentityMatched || !d.Status.Complete() || d.Source != cache.SourceCollected || len(d.Commands) != 1 {
			continue
		}
		proof := d.Commands[0]
		switch proof.Command {
		case "running-config", "show running-config", "display current-configuration":
		default:
			continue
		}
		if !d.MatchesCommand(proof.Command) || proof.Failure != "" || proof.Identity != cache.IdentityMatched || proof.CollectionID == "" {
			continue
		}
		o, ok := m.Capture.Answer(proof.Command)
		if !ok || !o.OK() || o.Identity != cache.IdentityMatched || o.CollectionID != proof.CollectionID || o.Digest() != d.Commands[0].Digest || !o.RecordedAt.Equal(d.ObservedAt) || strings.TrimSpace(o.Raw) == "" {
			continue
		}
		text := o.Raw
		// Native snapshots include the echoed command and recorded prompt.
		// Strip only attested transport framing for comparison. The shared
		// backup command already represents a driver-extracted body.
		if proof.Command != "running-config" {
			lines, err := o.Body(ctx, nil)
			if err == nil {
				var body strings.Builder
				for _, line := range lines {
					body.WriteString(line.Text)
					body.WriteByte('\n')
				}
				text = body.String()
				if strings.TrimSpace(text) == "" {
					continue
				}
			}
		}
		norm, rule := config.VersionDigest(ctx, m.Device.Platform, text)
		if rule == "raw-v1" {
			norm = evidence.DigestString(o.Raw)
		}
		return &configSample{utc(o.RecordedAt), string(norm), rule, proof.Command}
	}
	return nil
}

// Carry the first confirmation forward only across adjacent equal versions.
// A late insertion can split, join or extend the immediately following run.
func (s *configSample) insert(ctx context.Context, tx *sql.Tx, key, id string) error {
	first, version := s.stamp, configVersionID(key, id)
	var prevNorm, prevRule, prevFirst, prevVersion, prevID string
	err := tx.QueryRowContext(ctx, `SELECT normalized,rule,first_at,version_id,collection_id FROM private_config_samples_v3
 WHERE device_key=? AND (observed_at,collection_id)<(?,?) ORDER BY observed_at DESC,collection_id DESC LIMIT 1`, key, s.stamp, id).Scan(&prevNorm, &prevRule, &prevFirst, &prevVersion, &prevID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if prevNorm == s.normalized && prevRule == s.rule {
		first, version = prevFirst, prevVersion
	}
	var nextNorm, nextRule, nextTime, nextVersion, nextFirst, nextID string
	err = tx.QueryRowContext(ctx, `SELECT normalized,rule,observed_at,version_id,first_at,collection_id FROM private_config_samples_v3
 WHERE device_key=? AND (observed_at,collection_id)>(?,?) ORDER BY observed_at,collection_id LIMIT 1`, key, s.stamp, id).Scan(&nextNorm, &nextRule, &nextTime, &nextVersion, &nextFirst, &nextID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		nf, nv := nextTime, nextVersion
		matches := nextNorm == s.normalized && nextRule == s.rule
		// After rotation the first confirmation may live only in the
		// surviving representative. A late retry inside that interval
		// must preserve its original identity and first observation.
		within := nextFirst < nextTime && nextFirst <= s.stamp
		if matches && version == prevVersion && prevVersion != nextVersion && !within {
			// Retention can erase a whole intervening change. Equal surviving
			// neighbors with different identities are evidence of a gap.
			return s.deferConfirmation(ctx, tx, key, id, versionEdge{prevID, prevVersion, prevFirst}, versionEdge{nextID, nextVersion, nextFirst})
		}
		if matches {
			// A late confirmation may move first_at back, but must not
			// renumber an already published version.
			if within {
				first, version = nextFirst, nextVersion
			} else if version != prevVersion {
				first, version = min(first, nextFirst), nextVersion
			}
			nf, nv = first, version
		} else if within || nextVersion == prevVersion {
			// The original sample may already identify an earlier segment
			// after repeated late splits. Each new boundary needs its own ID.
			nv = string(evidence.NewHasher("configuration-split-v2").String("version", nextVersion).String("boundary", id).Sum())
		}
		if (nv != nextVersion || nf != nextFirst) && (within || nextVersion == prevVersion || matches) {
			// Keep immutable anchors. Reject a split or re-numbering of an
			// endpoint while there is unresolved evidence attached to it.
			if err = s.splitVersion(ctx, tx, key, id, nextVersion, nf, nv); err != nil {
				return err
			}
		}
	}
	return exec(ctx, tx, "INSERT INTO private_config_samples_v3 VALUES(?,?,?,?,?,?,?,?)", key, s.stamp, id, s.normalized, s.rule, first, version, s.command)
}

func (s *configSample) splitVersion(ctx context.Context, tx *sql.Tx, key, id, previous, first, version string) error {
	if err := exec(ctx, tx, `UPDATE private_config_samples_v3 SET first_at=?,version_id=? WHERE device_key=? AND version_id=? AND (observed_at,collection_id)>(?,?)`, first, version, key, previous, s.stamp, id); err != nil {
		return err
	}
	return verifyPending(ctx, tx)
}

func configVersionID(key, id string) string {
	return string(evidence.NewHasher("configuration-version-v1").String("device", key).String("collection", id).Sum())
}

// Replay each device in observation order, independently of the random batch
// identifier. Materialize only the ordered keys to avoid sorting each page.
func backfillConfigIndex(ctx context.Context, tx *sql.Tx) error {
	if err := exec(ctx, tx, `CREATE TEMP TABLE config_backfill(
    device_key TEXT, observed_at TEXT, collection_id TEXT,
    PRIMARY KEY(device_key,observed_at,collection_id)) WITHOUT ROWID;
    INSERT OR IGNORE INTO temp.config_backfill SELECT device_key,observed_at,collection_id FROM coverage
    WHERE dimension IN ('configuration','config') AND source='collected' AND status='complete'`); err != nil {
		return err
	}
	var after [3]string
	for {
		page, err := indexPage(ctx, tx, after)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return exec(ctx, tx, "DROP TABLE temp.config_backfill")
		}
		after = page[len(page)-1]
		for _, r := range page {
			member, err := loadMemberFor(ctx, tx, r[1], r[0], nil)
			if err != nil {
				return err
			}
			var cutoff string
			if err = tx.QueryRowContext(ctx, configCutoffSQL, r[1]).Scan(&cutoff); err != nil {
				return err
			}
			if sample := prepareConfig(ctx, member.Member); sample.eligible(cutoff) {
				if err = sample.insert(ctx, tx, r[0], r[1]); err != nil {
					return err
				}
			}
		}
	}
}

const versionRanking = `WITH confirmed AS (
 SELECT s.*,row_number() OVER(PARTITION BY device_key,version_id ORDER BY observed_at DESC,collection_id DESC) AS confirmation
 FROM private_config_samples_v3 s JOIN collections USING(collection_id) WHERE finished_at<>''
), versions AS (
 SELECT *,row_number() OVER(PARTITION BY device_key ORDER BY observed_at DESC,collection_id DESC) AS position
 FROM confirmed WHERE confirmation=1
) `

// ConfigurationVersions reads the latest representative of each change from
// the private view. The selector never widens to a different device or view.
func ConfigurationVersions(ctx context.Context, path, name string, sel device.Selector, limit int) ([]ConfigurationVersion, error) {
	out := []ConfigurationVersion{}
	if limit <= 0 {
		return nil, errors.New("environment: invalid version limit")
	}
	err := Read(WithPrivateEnvironment(ctx, name), path, func(db *sql.DB) error {
		version, err := configIndexVersion(ctx, db)
		if err != nil {
			return err
		}
		if version < 2 {
			return ErrConfigIndexMissing
		}
		rows, err := db.QueryContext(ctx, version.selectSQL(versionRanking)+`SELECT v.device_key,v.version_id,v.collection_id,c.module,v.first_at,v.observed_at,
 o.body_sha256,v.normalized,v.rule,o.bytes,m.device_json FROM versions v JOIN collections c USING(collection_id)
 JOIN private_members m USING(collection_id,device_key)
 JOIN observations o USING(collection_id,device_key) JOIN private_outputs p USING(observation_id)
 WHERE v.position<=? AND p.command=v.cmd AND o.observed_at=v.observed_at
 ORDER BY v.device_key,v.position`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r ConfigurationVersion
			var data []byte
			var first, last string
			if err := rows.Scan(&r.DeviceKey, &r.Version, &r.Collection, &r.Module, &first, &last, &r.Raw, &r.Normalized, &r.Rule, &r.Bytes, &data); err != nil {
				return err
			}
			var d device.Device
			if json.Unmarshal(data, &d) != nil || cache.DeviceKey(d, d.Labels["view"]) != r.DeviceKey {
				return integrityError("invalid_configuration_device")
			}
			if !sel.Match(d) {
				continue
			}
			r.Device = d.ID
			if r.First, err = time.Parse(time.RFC3339Nano, first); err != nil {
				return err
			}
			if r.Last, err = time.Parse(time.RFC3339Nano, last); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func indexPage(ctx context.Context, tx *sql.Tx, after [3]string) ([][3]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT device_key,collection_id,observed_at FROM temp.config_backfill
    WHERE (device_key,observed_at,collection_id)>(?,?,?)
    ORDER BY device_key,observed_at,collection_id LIMIT 128`, after[0], after[2], after[1])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var page [][3]string
	for rows.Next() {
		var row [3]string
		if err = rows.Scan(&row[0], &row[1], &row[2]); err != nil {
			return nil, err
		}
		page = append(page, row)
	}
	return page, rows.Err()
}

// The original representative might have been retired. Check the retained
// proof against the replayed member and the rule that produced the digest.
func verifyConfigSample(ctx context.Context, db *sql.DB, ref [2]string, m Member, version configIndex) error {
	var cutoff string
	if err := db.QueryRowContext(ctx, configCutoffSQL, ref[0]).Scan(&cutoff); err != nil {
		return err
	}
	sample := prepareConfig(ctx, m)
	if !sample.eligible(cutoff) {
		sample = nil
	}
	var stamp, rule, first, command string
	var normalized, id evidence.Digest
	query := version.selectSQL(`SELECT observed_at,normalized,rule,first_at,version_id,cmd,0 FROM private_config_samples_v3
 WHERE collection_id=?1 AND device_key=?2`)
	if version == ConfigurationIndexVersion {
		query += ` UNION ALL SELECT observed_at,normalized,rule,observed_at,owner,cmd,1 FROM private_config_pending_v3
   WHERE collection_id=?1 AND device_key=?2`
	}
	var pending bool
	err := db.QueryRowContext(ctx, query, ref[0], ref[1]).Scan(&stamp, &normalized, &rule, &first, &id, &command, &pending)
	if pending && string(id) != configVersionID(ref[1], ref[0]) {
		return integrityError("invalid_pending_owner")
	}
	if errors.Is(err, sql.ErrNoRows) && sample == nil {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, parseErr := time.Parse(time.RFC3339Nano, first)
	if sample == nil || stamp != sample.stamp || command != sample.command || parseErr != nil || first > stamp || !normalized.Valid() || !id.Valid() || rule == "" {
		return integrityError("invalid_configuration_sample")
	}
	if rule == "raw-v1" {
		output, _ := m.Capture.Answer(command)
		if evidence.DigestString(output.Raw) != normalized {
			return integrityError("invalid_configuration_body")
		}
	} else if sample.rule != "raw-v1" && (rule != sample.rule || string(normalized) != sample.normalized) {
		return integrityError("invalid_configuration_normalization")
	}
	return nil
}
