-- Peer relationship queries. Phase 4 Step 2 (SPEC §7.17.3).
--
-- Read-side and write-side for the signed agreement between two instances.
--
-- REVOCATION IS FILTERED IN SQL HERE, ON EVERY READ, and that is the point.
-- SPEC §7.17.3 makes a peer relationship revocable by either side at any time,
-- and the plan's own verification for Step 2 is "a revoked peer returns from no
-- query" — including discovery, which is the path a revocation is most likely
-- to survive in because it was written first and tested last. A `revoked_at IS
-- NULL` a caller can forget is a filter that will be forgotten; a revoked peer
-- one query forgot is a peer the mesh still talks to.
--
-- Expiry is NOT filtered here. An expired agreement is still a row, and the
-- reader decides whether to honour it — see Relationship.Live. Folding expiry
-- into SQL would make "lapsed" and "revoked" the same observation at every call
-- site, which is precisely the distinction §7.17.3 needs kept.

-- name: CreatePeerRelationship :one
INSERT INTO peer_relationships (
    local_instance_id, remote_instance_id, tier, agreement_signature, agreement_expires_at
)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: RevokePeerRelationship :one
-- Idempotent, and deliberately NOT `revoked_at = now()` unconditionally: a second
-- revocation must not move the timestamp, because "when did we stop peering with
-- this instance" is an audit question and re-revoking must not be able to answer
-- it twice. The COALESCE keeps the FIRST revocation time.
UPDATE peer_relationships
SET revoked_at = COALESCE(revoked_at, now())
WHERE id = $1
RETURNING *;

-- name: QueryLivePeerRelationships :many
-- The sanctioned read. Revoked rows are excluded in SQL, and the tier filter is
-- applied by the caller so one query serves every tier selection.
--
-- Ordered by tier rank then by remote id, so the same input yields the same
-- order: clock or map-iteration order leaking into a peering list is a real and
-- invisible bug, and the discovery path depends on a stable order to rank.
SELECT pr.*
FROM peer_relationships pr
JOIN federation_peers fp ON fp.id = pr.remote_instance_id
WHERE pr.local_instance_id = $1
  AND pr.revoked_at IS NULL
ORDER BY CASE pr.tier
           WHEN 'full' THEN 4
           WHEN 'metadata' THEN 3
           WHEN 'discovery' THEN 2
           WHEN 'relay' THEN 1
           ELSE 0
         END DESC,
         pr.remote_instance_id;

-- name: GetPeerRelationship :one
-- Deliberately does NOT filter revoked_at: this is the one read whose job is to
-- answer "does this agreement exist, and is it revoked?" for an audit and for
-- re-establishing a relationship. Every other read goes through
-- QueryLivePeerRelationships.
SELECT * FROM peer_relationships WHERE id = $1;

-- name: GetPeerRelationshipByPair :one
-- The idempotency check before Create, so re-running a handshake updates rather
-- than colliding on peer_relationships_pair_unique.
SELECT * FROM peer_relationships
WHERE local_instance_id = $1 AND remote_instance_id = $2;

-- name: DeletePeerRelationship :exec
-- Hard delete is NOT how revocation works; see RevokePeerRelationship. This exists
-- for removing a relationship when the REGISTRY row is being purged and the
-- relationship row must not outlive it, which the CASCADE on remote_instance_id
-- already handles — so its only remaining caller is a test teardown.
DELETE FROM peer_relationships WHERE id = $1;

-- DELETED, and the reason is worth recording because it is the rule this repo
-- already applies to every surviving mutation: a query with no caller is DEAD
-- CODE, not a gap in test coverage.
--
-- There was a ListRelationshipsByRemote ("who peers with us", for deciding
-- whether an inbound request comes from an established partner). Mutation M3
-- removed its `revoked_at IS NULL` filter and SURVIVED, because nothing calls it
-- and no test does either — a spec that protects a state no code can reach.
--
-- It will be needed when the INBOUND path is written, and it should be written
-- THEN, with the inbound path and a test that uses it. Speculative SQL is code
-- whose revocation semantics nobody has ever needed to get right, which is
-- exactly the property that must not be left untested. Deleting it also removes a
-- second read path that would need its own "every read filters revoked_at" audit
-- the day it is revived.

