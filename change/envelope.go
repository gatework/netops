package change

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
)

// SchemaVersion is the version of the Envelope document.
const SchemaVersion = 2

// Envelope is the portable form of a plan for review, approval and later
// execution. Digest covers every other field, so any edit is detected on
// decode. Sensitive commands are stored in full: envelopes are private
// files and must be handled like credentials.
type Envelope struct {
	Schema   int             `json:"schema"`
	Meta     Meta            `json:"meta"`
	Target   device.Device   `json:"target"`
	Kind     Kind            `json:"kind"`
	Change   json.RawMessage `json:"change"`
	Baseline evidence.Digest `json:"baseline"`
	Restore  evidence.Digest `json:"restore,omitempty"`
	Script   Script          `json:"script"`
	Digest   evidence.Digest `json:"digest"`
}

// String identifies the envelope without printing its private body.
func (e Envelope) String() string { return "envelope " + e.Digest.Short() }

// GoString omits the script and intent in debug output.
func (e Envelope) GoString() string { return e.String() }

// Envelope encodes p.
func (p *Plan[M]) Envelope() (Envelope, error) {
	var err error
	e := Envelope{
		Schema: SchemaVersion, Meta: p.meta, Target: p.target.Clone(), Kind: p.change.Kind(),
		Change: bytes.Clone(p.body), Baseline: p.baseline, Restore: p.restore, Script: p.script.clone(),
	}
	if e.Digest, err = e.sum(); err != nil {
		return Envelope{}, err
	}
	return e, nil
}

// Digest returns the tamper-evident digest of the plan.
func (p *Plan[M]) Digest() (evidence.Digest, error) {
	e, err := p.Envelope()
	return e.Digest, err
}

// CheckDigest validates the portable identity without requiring registered
// decoders. Consumers must still use Codec.Decode before executing a plan.
func (e Envelope) CheckDigest() error {
	if e.Schema != SchemaVersion || !e.Digest.Valid() {
		return fmt.Errorf("%w: envelope schema or digest", ErrInvalid)
	}
	if err := e.Meta.validate(); err != nil {
		return err
	}
	sum, err := e.sum()
	if err != nil {
		return err
	}
	if sum != e.Digest {
		return fmt.Errorf("%w: envelope digest mismatch", ErrInvalid)
	}
	return nil
}

// SaveMemberDigest binds one reviewed plan (including its target and baseline)
// to the procedure approved for that target ID. Submit the resulting member
// digests to SetDigest. The domain versions the persistence policy.
func SaveMemberDigest(plan evidence.Digest, target string, procedure evidence.Digest) (evidence.Digest, error) {
	if !plan.Valid() || target == "" || !procedure.Valid() {
		return "", fmt.Errorf("%w: invalid save member", ErrInvalid)
	}
	return evidence.NewHasher("netops/deploy/save/v1").
		String("plan", string(plan)).String("target", target).String("procedure", string(procedure)).Sum(), nil
}

// SetDigest identifies a nonempty set of distinct reviewed plans. The order
// of the input does not affect the result.
func SetDigest(digests []evidence.Digest) (evidence.Digest, error) {
	if len(digests) == 0 {
		return "", fmt.Errorf("%w: empty change set", ErrInvalid)
	}
	seen := make(map[evidence.Digest]bool, len(digests))
	values := make([]string, len(digests))
	for i, d := range digests {
		if !d.Valid() || seen[d] {
			return "", fmt.Errorf("%w: invalid or duplicate plan digest", ErrInvalid)
		}
		seen[d] = true
		values[i] = string(d)
	}
	return evidence.NewHasher("netops/change-set/v1").Set("plans", values).Sum(), nil
}

// sum hashes the canonical JSON of the envelope without its digest.
func (e Envelope) sum() (evidence.Digest, error) {
	e.Digest = ""
	var compact bytes.Buffer
	if err := json.Compact(&compact, e.Change); err != nil {
		return "", &planError{ErrInvalid, "change body", err}
	}
	e.Change = compact.Bytes()
	body, err := json.Marshal(e)
	if err != nil {
		return "", &planError{ErrInvalid, "encode envelope", err}
	}
	return evidence.DigestOf(body), nil
}

// Codec decodes envelopes of model M with an explicit table of change
// kinds. It is immutable and safe for concurrent use.
type Codec[M any] struct {
	fp    Fingerprint[M]
	kinds map[Kind]func([]byte) (Change[M], error)
}

// Decoder decodes the JSON body of one change kind.
type Decoder[M any] struct {
	Kind   Kind
	Decode func([]byte) (Change[M], error)
}

// DecodeAs returns a Decoder that unmarshals into C.
func DecodeAs[M any, C Change[M]](kind Kind) Decoder[M] {
	return Decoder[M]{Kind: kind, Decode: func(b []byte) (Change[M], error) {
		var c C
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if !json.Valid(b) {
			return nil, fmt.Errorf("%w: invalid body", ErrInvalid)
		}
		if err := dec.Decode(&c); err != nil {
			return nil, &planError{ErrInvalid, "decode body", err}
		}
		return c, nil
	}}
}

// NewCodec builds a codec for the fingerprint and kinds.
func NewCodec[M any](fp Fingerprint[M], decoders ...Decoder[M]) (*Codec[M], error) {
	if fp == nil {
		return nil, fmt.Errorf("%w: nil fingerprint", ErrInvalid)
	}
	c := &Codec[M]{fp: fp, kinds: map[Kind]func([]byte) (Change[M], error){}}
	for _, d := range decoders {
		if !d.Kind.Valid() || d.Decode == nil {
			return nil, fmt.Errorf("%w: decoder", ErrInvalid)
		}
		if _, dup := c.kinds[d.Kind]; dup {
			return nil, fmt.Errorf("%w: duplicate decoder %s", ErrInvalid, d.Kind)
		}
		c.kinds[d.Kind] = d.Decode
	}
	return c, nil
}

// Decode verifies the envelope digest and schema, decodes the change and
// rebuilds the plan exactly as reviewed: the script is taken from the
// envelope, not re-rendered, so what executes is what was approved.
func (c *Codec[M]) Decode(body []byte) (*Plan[M], error) {
	if c == nil || c.fp == nil || !json.Valid(body) {
		return nil, fmt.Errorf("%w: invalid envelope", ErrInvalid)
	}
	var e Envelope
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return nil, &planError{ErrInvalid, "decode envelope", err}
	}
	if err := e.CheckDigest(); err != nil {
		return nil, err
	}
	ch, err := c.intent(e.Kind, e.Change)
	if err != nil {
		return nil, err
	}
	target := e.Target.Normalize()
	if err := target.Validate(); err != nil {
		return nil, &planError{ErrInvalid, "validation", err}
	}
	if err := e.Script.validate(); err != nil {
		return nil, err
	}
	if !e.Baseline.Valid() || (e.Restore != "" && !e.Restore.Valid()) {
		return nil, fmt.Errorf("%w: envelope digests", ErrInvalid)
	}
	p := &Plan[M]{
		body: e.Change, decode: c.kinds[e.Kind], meta: e.Meta, target: target, change: ch, fp: c.fp,
		baseline: e.Baseline, script: e.Script.clone(), restore: e.Restore,
	}
	resolved, err := p.Digest()
	if err != nil || resolved != e.Digest {
		return nil, fmt.Errorf("%w: noncanonical plan", ErrInvalid)
	}
	return p, nil
}

// Decoders must be deterministic and allocate a fresh intent on each call.
func (c *Codec[M]) intent(k Kind, body []byte) (Change[M], error) {
	decode, ok := c.kinds[k]
	if !ok {
		return nil, fmt.Errorf("%w: unknown change kind", ErrInvalid)
	}
	ch, err := decode(bytes.Clone(body))
	if err != nil {
		return nil, &planError{ErrInvalid, "decode intent", err}
	}
	if nilChange(ch) || ch.Kind() != k {
		return nil, fmt.Errorf("%w: decoder returned wrong kind", ErrInvalid)
	}
	if err := ch.Validate(); err != nil {
		return nil, &planError{ErrInvalid, "validation", err}
	}
	encoded, err := json.Marshal(ch)
	var compact bytes.Buffer
	if err != nil || json.Compact(&compact, body) != nil || !sameIntent(encoded, compact.Bytes()) {
		return nil, fmt.Errorf("%w: intent did not round trip", ErrInvalid)
	}
	return ch, nil
}

func nilChange[M any](ch Change[M]) bool {
	if ch == nil {
		return true
	}
	v := reflect.ValueOf(ch)
	k := v.Kind()
	return (k == reflect.Pointer || k == reflect.Map || k == reflect.Slice || k == reflect.Func || k == reflect.Chan) && v.IsNil()
}

// sameIntent permits reordered object keys without losing fields or rounding
// integers. Keep the original bytes for the digest of the reviewed document.
func sameIntent(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if len(a) != len(b) {
		return false
	}
	parse := func(raw []byte) any {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			return nil
		}
		return v
	}
	return reflect.DeepEqual(parse(a), parse(b))
}
