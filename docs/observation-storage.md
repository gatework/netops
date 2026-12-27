# Observation storage in v2

A live receipt identifies the actual commands attempted. A snapshot chooses a
current answer for each command. A published environment collection preserves the
selected evidence for a particular run. These three operations can have
different outcomes for the same device.

## Snapshot decisions

Implement `ops.Snapshots.MergeReport(ctx, fresh)` by returning the merged
capture, a `cache.MergeReport` in **input order**, and an error. The optional
`MergeCommandsReport` path lets a current-only refresh preserve unrelated
files without reading their bodies. Both store implementations decide under
the same writer and generation locks as publication. Repeated commands
occupy separate report positions. An initial full capture keeps every
procedure step. A selective refresh on an empty store chooses the best
answer per command immediately. For repeated procedures replay the pinned
batch, since a later refresh can collapse repeated steps in a snapshot.

| Outcome | Meaning |
| --- | --- |
| `persisted` | The observation became current. A failed observation can be current when no success exists. |
| `identical` | The same command, timestamp, bytes and failure were already current. |
| `superseded` | Another execution of this command won. |
| `retained_success` | A successful observation won over this failed response. |
| `failed` | The merge could not be committed. |

For a live attempt, `Receipt.Stored` is true only when every input is
persisted or identical. Use `Receipt.Snapshot` to diagnose a mixed outcome.
For an automatic refresh, `Freshness.Attempt` describes the live attempt and
`Freshness.Receipt` describes the selected answer, which may reuse history.
A commit to an immutable collection sets `BatchStored` on the published
copy. A delayed response can therefore be replayable with `stored=false`
and `batch_stored=true`. Do not infer transport success from either flag.
Keep command names and related private metadata out of public logs.

## Publishing and replaying

Supply a receipt for the exact device and logical view, including the command
name, UTC observation time, digest, failure and source of each observed step.
Use `environment.AttestedMember` to select just the attested outputs from
a larger capture. Use `environment.MatchCommands` for exact membership.
The store verifies every write with or without a projection. An unavailable
command has no digest, observation time or output. A failed device can still
be published without raw outputs.

`cache.AlignCommands` first assigns physical positions by command, timestamp,
digest, failure and occurrence within a dimension. A second dimension can
refer to the same occurrence. A repeated command within one dimension must
consume another occurrence. A shared historical observation can be reused
under one TTL and a fallback under another. The single physical proof then
uses fallback, leaving individual dimension receipts intact. Replaying a
projection must use the same position order and verified source.

The v2 SQLite environment checks its schema version, private member digest
and observation witnesses on replay. Digests detect accidental corruption
and do not authenticate a database controlled by another writer. A v1
database must be replaced by a fresh collection under the v2 data root.
There is no automatic migration or legacy read fallback.

## Reading a subset of the current cache

Call `environment.CurrentMembersFor` with the module, selected inventory,
and requested dimensions. When one receipt groups several dimensions, pass
the exact required command names as well. These names determine which
bodies are read. An empty target list covers every identity in the module.
Use `environment.WithPrivateEnvironment` to bind the database to the
expected environment name before querying it.

The query limits the history to the requested devices before ranking runs.
It chooses the latest acquisition for each device, including failed attempts,
then checks the complete receipt and loads only the selected bodies. This
keeps a partial acquisition from silently borrowing older evidence. Inspect
`MemberRead.Err` before using each member. A corrupt member returns its key
and collection ID with no evidence. A change of database generation aborts
the whole read. `CurrentMembers` retains its strict all-members contract.

The `v2_locations` view extends `v1_locations` with optional `region`,
`vrf` and `vni`. SQL NULL means unknown scope. Opening a private v2 store for
writing installs a separate table for scoped claims and both public views in
one transaction. Earlier v2 writers can still insert the original seven
columns into `locations`. Both views include old and new rows. Each scoped
row has its own private primary key, even for otherwise identical claims
from different VRFs. Deleting its observation or member removes the claim.

Public exports omit internal row IDs and raw command bodies. Exporting an
older v2 archive leaves it untouched and represents its missing scopes as
NULL. Exporting with a pre-2.3 tool preserves the original view only.

## Displaying configuration changes

Keep the source document, normalized lines and both digests private. A
dialect can pair an ancestor and a child expression in
`config.Dialect.SensitiveBlocks`. The matched child and all descendants
are hidden. Omitting the child hides the entire matched block. Supply
unmasked ancestors in order to `MaskAt`, `MaskPath` or `MaskBlock`.
Use `Document.Masked` to display an entire document. The single-line
`Dialect.Mask` cannot identify a parent block.

`ops.Compare` computes the edit script and structural changes before
masking either side. A secret-only change still has a location, change
kind and nonzero line counts, even when both replacements look identical.
The projection protects unified context, inserted and removed blocks,
parent paths and compliance subjects. Use the appropriate vendor profile.
A generic syntax definition cannot infer unknown credential conventions.
