-- Change propagation, quorum, and divergence. Phase 4 Step 4
-- (SPEC §7.18.1).
--
-- The property: conflicts resolve in a SPECIFIED ORDER — recency plus trust
-- weight, then community vote, then steward arbitration, then fork — and a
-- later, cheaper pass must never pre-empt an earlier, dearer one. Everything in
-- this migration exists to make that order observable and unskippable.
--
-- 'forked' is a TERMINAL and legitimate outcome, not a pending failure. Forking
-- is what §7.18.1 calls the outcome when resolution is genuinely ambiguous.

-- name: CreateMetadataChange :one
INSERT INTO metadata_changes (
    origin_instance_id, origin_user_key, instance_signature,
    entity_type, entity_id
)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: SetMetadataChangeState :one
-- The only way a change's state ever changes. Centralised so the transition
-- TABLE below is the single place the legal order is stated: a caller cannot
-- apply a change and skip the record of having applied it.
UPDATE metadata_changes
SET state = $2
WHERE id = $1
RETURNING *;

-- name: MarkMetadataChangeDiverged :one
-- A divergence marker. Set ONLY here, and only to a row that is actually
-- being marked as the other side of a conflict.
--
-- `diverged_from` is SELF-REFERENTIAL: it points at the change this one is
-- retained alongside. Both rows are kept (§7.18.1: "if two versions of truth
-- are needed, both are kept"), so the pair is walked from either end and users
-- can see which instances hold which version.
UPDATE metadata_changes
SET diverged_from = $2,
    state = 'forked'
WHERE id = $1
  AND diverged_from IS NULL
  AND $2 <> $1
  AND $2 IS NOT NULL
RETURNING *;

-- name: GetMetadataChange :one
SELECT * FROM metadata_changes WHERE id = $1;

-- name: ListMetadataChangesForEntity :many
-- Every version held for one entity, newest first. This is the read behind
-- "users can see which instances hold which version": a single row would show
-- only one version, which is exactly what the divergence marker exists to
-- prevent.
SELECT * FROM metadata_changes
WHERE entity_type = $1 AND entity_id = $2
ORDER BY created_at DESC;

-- name: ListPendingMetadataChanges :many
-- The quorum queue: changes awaiting confirmation, oldest first so a starved
-- change cannot be overtaken indefinitely by a flood of newer ones.
SELECT * FROM metadata_changes
WHERE state = 'pending'
ORDER BY created_at ASC;

-- name: CountQuorumConfirmations :one
-- How many DISTINCT trusted peers have confirmed a pending change.
--
-- count(DISTINCT confirming_instance_id) and not count(*): §7.18.1 says "three
-- trusted peers confirm", which is three PEERS. An instance that confirms the
-- same change ten times is one peer, and counting rows would let it manufacture
-- a quorum alone.
SELECT count(DISTINCT confirming_instance_id) AS confirmations
FROM metadata_change_confirmations
WHERE metadata_change_id = $1;

-- name: AddQuorumConfirmation :one
-- Idempotent per (change, confirming instance) so a retry cannot inflate the
-- count — the same reason RevokeAttestation is idempotent.
INSERT INTO metadata_change_confirmations (metadata_change_id, confirming_instance_id, note)
VALUES ($1, $2, $3)
ON CONFLICT (metadata_change_id, confirming_instance_id)
DO UPDATE SET note = EXCLUDED.note
RETURNING *;

-- name: ListQuorumConfirmations :many
SELECT * FROM metadata_change_confirmations
WHERE metadata_change_id = $1
ORDER BY confirming_instance_id;

-- name: SetQuorumRule :one
-- The receiver's own quorum rule. §7.18.1 makes it explicitly "a per-instance
-- rule ... (e.g. three trusted peers confirm)": a constant in code would be a
-- protocol decision disguised as an implementation detail, and §7.18.1's own
-- "e.g." means the number is not fixed by the spec.
INSERT INTO quorum_rules (
    instance_id, required_confirmations
)
VALUES ($1, $2)
ON CONFLICT (instance_id)
DO UPDATE SET required_confirmations = EXCLUDED.required_confirmations,
              updated_at = now()
RETURNING *;

-- name: GetQuorumRule :one
-- Returns no row when unset. The service turns that into the documented default
-- of 3, which is §7.18.1's own example rather than an invented constant.
SELECT * FROM quorum_rules WHERE instance_id = $1;

-- name: ListCommunityVotes :many
SELECT * FROM metadata_change_votes
WHERE metadata_change_id = $1
ORDER BY cast_at;

-- name: AddCommunityVote :one
-- One vote per user per change, and a vote can be CHANGED while a dispute is
-- live: §7.18.1's community vote is a live tally, not a sealed ballot. A
-- revised vote overwrites rather than appends, which is also what keeps
-- metadata_change_votes_one_per_user meaningful.
INSERT INTO metadata_change_votes
    (metadata_change_id, voter_user_id, side, weight, note)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (metadata_change_id, voter_user_id)
DO UPDATE SET side = EXCLUDED.side,
              weight = EXCLUDED.weight,
              note = EXCLUDED.note,
              cast_at = now()
RETURNING *;

-- name: TallyCommunityVotes :one
-- The tally, trust-weighted: unweighted headcounts AND weighted totals, so the
-- resolver can report both.
--
-- §7.18.1 weighs resolution by trust, and a community vote counting a lapsed
-- contributor equally with a high-trust user is a headcount, not a community
-- vote. The weight is a column on the vote row, SNAPSHOTTED at cast time from
-- the voter's attestation weight at this receiver (attestation.go's
-- EffectiveWeight).
--
-- Snapshotted rather than joined live, and that is a deliberate trade: a live
-- join would silently re-weight every past ballot the instant a receiver changed
-- its policy toward an attestor, so a dispute already decided would be decided
-- differently on a re-read. The snapshot makes the tally stable and auditable;
-- a dispute reopened after a policy change is re-voted, not re-scored.
SELECT
    count(*) FILTER (WHERE side = 'keep')             AS keep_votes,
    count(*) FILTER (WHERE side = 'discard')          AS discard_votes,
    COALESCE(sum(weight) FILTER (WHERE side = 'keep'), 0)    AS weighted_keep,
    COALESCE(sum(weight) FILTER (WHERE side = 'discard'), 0) AS weighted_discard
FROM metadata_change_votes
WHERE metadata_change_id = $1;

-- name: CreateStewardArbitration :one
-- A steward's decision. Recorded as a ROW, never a state transition, because
-- arbitration is the third of four ordered passes: recording it in the change's
-- state would make the order unobservable and let a later cheap pass overwrite
-- what a dearer one decided.
INSERT INTO steward_arbitrations (
    metadata_change_id, steward_user_id, outcome, rationale
)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetLatestStewardArbitration :one
-- The most recent arbitration for a change. A change may be arbitrated more than
-- once as new evidence appears, and the LATEST is what stands: taking the first
-- would freeze a decision that a steward has since revised.
SELECT * FROM steward_arbitrations
WHERE metadata_change_id = $1
ORDER BY decided_at DESC
LIMIT 1;

-- name: ListForks :many
-- Every fork on an entity, for the operator surface that makes divergence
-- visible rather than silent. 'forked' rows only, so this cannot drift into a
-- general change log.
SELECT * FROM metadata_changes
WHERE entity_type = $1 AND entity_id = $2 AND state = 'forked'
ORDER BY created_at DESC;

-- name: ListMetadataChangesByInstance :many
-- The audit read: everything one instance has pushed, for an operator asking
-- "which changes is this instance trying to make us apply".
SELECT * FROM metadata_changes
WHERE origin_instance_id = $1
ORDER BY created_at DESC;
