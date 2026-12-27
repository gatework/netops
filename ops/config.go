package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/baseline"
	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/diff"
	"github.com/gatework/netops/v2/event"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/parse"
	"github.com/gatework/netops/v2/secret"
)

// BackupRequest backs up running configurations into the archive.
type BackupRequest struct {
	Devices []device.Device
	// Dialect returns the configuration dialect used for normalization.
	Dialect func(device.Device) config.Dialect
	Dialer  Dialer
	Archive Archive
	Source  string // recorded with each version; default "backup"
	Workers int
	Timeout time.Duration
	Events  batch.Events[config.Archived]
	// Pacing adds retries of transient failures and a per-site cap.
	Pacing Pacing
	// Notify publishes config.changed for configurations that changed since
	// their previous version.
	Notify Notify
	Now    func() time.Time
}

// Backup collects each configuration, normalizes it and archives it. An
// unchanged configuration is recorded as checked, not stored again.
func Backup(ctx context.Context, r BackupRequest) (batch.Report[config.Archived], error) {
	if r.Dialer == nil || r.Archive == nil || r.Dialect == nil {
		return batch.Report[config.Archived]{}, fmt.Errorf("ops: backup: missing dependency")
	}
	now := clock(r.Now)
	source := r.Source
	if source == "" {
		source = "backup"
	}
	rep, err := batch.Run(ctx, r.Devices, pace(r.Pacing, batch.Options[config.Archived]{
		Workers: r.Workers, Timeout: r.Timeout, Events: r.Events, Now: now,
		CloneValue: func(a config.Archived) config.Archived { a.Previous = cloneVersion(a.Previous); return a },
		Task: func(ctx context.Context, d device.Device) (config.Archived, error) {
			text, at, err := runningConfig(ctx, r.Dialer, d)
			if err != nil {
				return config.Archived{}, err
			}
			doc, err := config.Parse(ctx, text, r.Dialect(d.Clone()), parse.Limits{})
			if err != nil {
				return config.Archived{}, configParseError("ops: backup: parse", err)
			}
			return r.Archive.Put(ctx, config.Backup{Device: cache.DeviceKey(d, d.Labels["view"]), Text: text, Normalized: doc.Digest(), At: at, Source: source})
		},
	}))
	for _, res := range rep.Results {
		if a := res.Value; res.State == batch.StateSucceeded && a.Changed && a.Previous != nil {
			r.Notify.emit(ctx, event.KindConfigChanged, assess.SeverityLow, a.Version.At, res.Device,
				fmt.Sprintf("configuration changed: version %d replaces %d", a.Version.Seq, a.Previous.Seq),
				event.Fields("version", event.Int(a.Version.Seq), "previous", event.Int(a.Previous.Seq), "digest", a.Version.Digest.Short())...)
		}
	}
	if err != nil {
		return rep, fmt.Errorf("ops: backup: %w", err)
	}
	return rep, nil
}

// Preserve cancellation and deadline classifications. Operation labels
// are static: configuration names and device text may be sensitive.
func configParseError(op string, err error) error {
	code := failure.CodeInvalid
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		code = failure.Primary(err)
	case errors.Is(err, parse.ErrLimit):
		code = failure.CodeLimit
	}
	return failure.Wrap(code, op, err)
}

func cloneVersion(v *config.Version) *config.Version {
	if v == nil {
		return nil
	}
	cloned := *v
	return &cloned
}

// runningConfig only accepts driver-verified evidence from the selected device.
func runningConfig(ctx context.Context, dialer Dialer, d device.Device) (string, time.Time, error) {
	var text string
	var at time.Time
	opErr, closeErr := dialer.Open(ctx, d.Clone(), func(ctx context.Context, s Session) error {
		cfg, raw, err := CaptureConfig(ctx, s)
		raw, err = BindCapture(d, raw, err)
		if err != nil {
			return err
		}
		text, at = strings.TrimRight(cfg, "\n")+"\n", raw.RecordedAt()
		return nil
	})
	if err := errors.Join(opErr, closeErr); err != nil {
		return "", at, err
	}
	if at.IsZero() {
		return "", at, failure.New(failure.CodeIncomplete, "missing configuration")
	}
	return text, at, nil
}

// Comparison is the difference between two configurations.
type Comparison struct {
	Changed bool          `json:"changed"`
	Exact   bool          `json:"exact"`
	Added   int           `json:"added"`
	Removed int           `json:"removed"`
	Changes []diff.Change `json:"changes"`
	// Unified is the masked unified diff of the normalized texts.
	Unified string `json:"unified"`
}

// Compare diffs two configurations of one dialect after normalization:
// a structural block diff plus a unified text diff, both with secrets
// masked. Use it for device against device, two archived versions, or a
// device against its intended configuration.
func Compare(ctx context.Context, a, b string, labelA, labelB string, d config.Dialect) (Comparison, error) {
	da, err := config.Parse(ctx, a, d, parse.Limits{})
	if err != nil {
		return Comparison{}, configParseError("ops: compare: first", err)
	}
	db, err := config.Parse(ctx, b, d, parse.Limits{})
	if err != nil {
		return Comparison{}, configParseError("ops: compare: second", err)
	}
	script := diff.Lines(da.Normalized(), db.Normalized(), diff.Options{})
	added, removed := script.Stats()
	changes := diff.Tree(da, db, diff.TreeOptions{})
	for i, change := range changes {
		changes[i].Path = d.MaskPath(change.Path)
		changes[i].Line = d.MaskAt(change.Path, change.Line)
		changes[i].Block = d.MaskBlock(change.Path, change.Block)
	}
	// Compare the originals, then project each side in its own ancestry.
	// An equal context line can move into or out of a protected block.
	left, right := da.Masked(), db.Masked()
	for i, edit := range script.Edits {
		switch {
		case edit.B < 0:
			script.Edits[i].Text = left[edit.A]
		case edit.A >= 0 && left[edit.A] != right[edit.B]:
			script.Edits[i].Text = secret.Mask
		default:
			script.Edits[i].Text = right[edit.B]
		}
	}
	return Comparison{
		Changed: da.Digest() != db.Digest(), Exact: script.Exact, Added: added, Removed: removed,
		Changes: changes, Unified: diff.Unified(script, d.Mask(labelA), d.Mask(labelB), 3, nil),
	}, nil
}

// Compliance checks a configuration against the device's baseline and
// returns the violations as findings of rule "baseline.<rule id>".
func Compliance(ctx context.Context, d device.Device, text string, dialect config.Dialect, profile baseline.Profile) ([]assess.Finding, error) {
	doc, err := config.Parse(ctx, text, dialect, parse.Limits{})
	if err != nil {
		return nil, configParseError("ops: compliance: parse", err)
	}
	resolved, err := profile.Resolve(d)
	if err != nil {
		return nil, err
	}
	severity := map[string]assess.Severity{}
	for _, r := range resolved.Rules() {
		severity[r.ID] = assess.SeverityMedium
		if s, err := assess.ParseSeverity(r.Severity); err == nil {
			severity[r.ID] = s
		}
	}
	var out []assess.Finding
	for _, v := range resolved.CheckConfig(doc) {
		subject := assess.NewSubject("device", d.Label())
		for _, b := range v.Block {
			subject = subject.Child("block", dialect.Mask(b))
		}
		f := assess.Finding{
			Rule: assess.RuleID("baseline." + ruleSlug(v.Rule)), Severity: severity[v.Rule],
			Category: assess.CategoryCompliance, Subject: subject, Title: v.Title,
			Expected: dialect.Mask(v.Pattern), Actual: v.Text,
			Fields: []evidence.Field{{Key: "kind", Value: string(v.Kind)}},
		}
		if v.Line > 0 {
			f.Evidence = []evidence.SourceRef{{Device: d.ID, Command: "configuration", Digest: doc.RawDigest(), Line: v.Line}}
		}
		out = append(out, f)
	}
	return out, nil
}

// ruleSlug turns a baseline rule ID into a rule ID segment.
func ruleSlug(id string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			return r
		case r >= 'A' && r <= 'Z':
			return r - 'A' + 'a'
		}
		return '_'
	}, id)
}
