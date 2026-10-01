-- Reputation attestation and per-receiver policy queries. Phase 4 Step 3
-- (SPEC §7.17.2).
--
-- §7.17.2 is explicit that honouring is "policy, per-receiver, and never
-- automatic", so every read here is scoped by a receiver and there is no query
-- that returns "all attestations we honour". A query that did would make the
-- default visible in the shape of the answer.

-- name: CreateAttestation :one
-- The claim and the rows to re-derive it, together. §7.17.2 forbids storing the
-- level without the events: a receiver that keeps only the claim has adopted a
-- second source of truth it cannot audit.
INSERT INTO reputation_attestations (
    attesting_instance_id, subject_user_id, subject_instance_id,
    claim, supporting_event_ids, expires_at, signature
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: RevokeAttestation :one
-- Idempotent, for the same reason peer_relationships.RevokePeerRelationship is:
-- the first withdrawal time is the audit fact and a retry must not move it.
UPDATE reputation_attestations
SET revoked_at = COALESCE(revoked_at, now())
WHERE id = $1
RETURNING *;

-- name: GetAttestation :one
-- Includes revoked and expired rows. This is the audit read: a receiver must be
-- able to see a WITHDRAWN claim beside the live one, or a revocation is invisible
-- to the very review that would catch a lying attestor.
SELECT * FROM reputation_attestations WHERE id = $1;

-- name: GetLiveAttestationForSubject :one
-- "What does the mesh believe about this user", and the only read a receiver's
-- honouring decision is made against.
--
-- Filters revoked_at IS NULL but NOT expires_at: an expired attestation is still
-- a stored claim, and whether to honour it is the reader's call at the moment it
-- is read. Folding expiry in here would make "lapsed" and "withdrawn" the same
-- observation, which is the distinction §7.17.2's steward arbitration needs.
--
-- Ordered newest first so a replacement supersedes its predecessor even where two
-- rows exist (which the partial unique index permits only for an expired-but-
-- unrevoked predecessor — see migration 98's note on that known limit).
SELECT * FROM reputation_attestations
WHERE subject_instance_id = $1
  AND subject_user_id = $2
  AND revoked_at IS NULL
ORDER BY issued_at DESC
LIMIT 1;

-- name: ListAttestationsByAttestor :many
-- The sybil audit: everything one instance has claimed, for an operator asking
-- "is this instance minting attestations for users it does not host". Revoked
-- rows included, for the same audit reason as GetAttestation.
SELECT * FROM reputation_attestations
WHERE attesting_instance_id = $1
ORDER BY issued_at DESC;

-- name: SetAttestationPolicy :one
-- Upsert, because a policy is a stance that CHANGES rather than an event that is
-- appended: "we used to weight instance A at 0.5 and now we reject it" is one
-- current policy, not two. The rationale is overwritten with it, so the reason
-- always matches the decision it explains.
INSERT INTO attestation_policies (
    receiver_instance_id, attestor_instance_id, decision, weight, rationale
)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (receiver_instance_id, attestor_instance_id)
DO UPDATE SET decision = EXCLUDED.decision,
              weight = EXCLUDED.weight,
              rationale = EXCLUDED.rationale,
              updated_at = now()
RETURNING *;

-- name: GetAttestationPolicy :one
-- The receiver's own policy toward one attestor. Returns no row when none exists,
-- which the service turns into ErrNoPolicy — never into an implicit accept.
SELECT * FROM attestation_policies
WHERE receiver_instance_id = $1 AND attestor_instance_id = $2;

-- name: ListAttestationPolicies :many
-- Every stance this receiver has taken, for the operator surface that makes an
-- unauthenticated attestation chain visible rather than silent.
SELECT * FROM attestation_policies
WHERE receiver_instance_id = $1
ORDER BY attestor_instance_id;

-- name: DeleteAttestationPolicy :exec
-- Removing a stance is NOT the same as rejecting: with no policy the attestor is
-- simply not honoured (ErrNoPolicy), which is indistinguishable in effect from
-- rejection but is a different recorded fact. Retained because an operator should
-- reject on purpose rather than by deletion.
DELETE FROM attestation_policies
WHERE receiver_instance_id = $1 AND attestor_instance_id = $2;
