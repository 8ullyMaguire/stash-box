-- Content plane queries: replicas, preservation policy, alerts. Phase 4 Step 5
-- (SPEC §7.18.2, §7.3, §4.1).
--
-- §4.1's precedence rule is the one that shapes this file: a per-entity override
-- ALWAYS beats the instance default. So the policy read is ONE query that returns
-- the EFFECTIVE value with the override already applied -- not a "get the
-- instance row, then look for an override" pair a caller could consult in either
-- order. A precedence rule that depends on lookup order is a precedence rule
-- somebody will eventually get wrong.

-- name: RecordReplica :one
-- Register that an instance hosts a scene. Upsert, because a re-hosted replica is
-- the SAME (scene, host) row with new hashes: §7.18.2's repair re-downloads into
-- the same slot, and a second row would make "how many replicas exist" a question
-- with two answers.
--
-- verified_ok is deliberately NOT reset to FALSE here. The last verification
-- result belongs to the replica's CONTENT, and a new upload has not been verified
-- -- but it also has not been found absent, and defaulting it FALSE would fire a
-- preservation alert for every repaired replica. last_verified_at stays NULL, which
-- is how "never verified" is expressed (see migration 100's note on the pair).
INSERT INTO content_replicas (
    scene_id, hosting_instance_id, manifest_hash, content_hash
)
VALUES ($1, $2, $3, $4)
ON CONFLICT (scene_id, hosting_instance_id)
DO UPDATE SET manifest_hash = EXCLUDED.manifest_hash,
              content_hash  = EXCLUDED.content_hash
RETURNING *;

-- name: GetReplica :one
SELECT * FROM content_replicas
WHERE scene_id = $1 AND hosting_instance_id = $2;

-- name: ListReplicasForScene :many
-- "Which instances hold this scene", newest first. The preservation check reads
-- this to count replicas, so it is the hottest query in the content plane.
SELECT * FROM content_replicas WHERE scene_id = $1 ORDER BY created_at DESC;

-- name: CountReplicasForScene :one
-- The count §7.18.2's alert is computed from. Separate from ListReplicasForScene
-- because the alert path needs one row and not the whole set: the difference is
-- not a micro-optimisation, it is what keeps a scene with many replicas from
-- materialising all of them to answer a yes/no question.
SELECT count(*) AS replicas FROM content_replicas WHERE scene_id = $1;

-- name: ListUnverifiedReplicas :many
-- The repair queue: §7.18.2's "a failed verification triggers re-download from a
-- healthy peer". Oldest first, so a replica that has been failing longest is
-- repaired first rather than the one most recently discovered bad.
SELECT * FROM content_replicas
WHERE verified_ok = FALSE
ORDER BY last_verified_at ASC NULLS FIRST, created_at ASC;

-- name: RecordVerification :one
-- The result of a random challenge (§7.18.2). The next challenge is DERIVED from
-- last_verified_at by the verifier, not stored, so it cannot be predicted from the
-- row -- which is what keeps the challenge random.
UPDATE content_replicas
SET verified_ok = $3,
    last_verified_at = now()
WHERE scene_id = $1 AND hosting_instance_id = $2
RETURNING *;

-- name: DeleteReplica :one
-- A replica is GONE, and the caller needs to know it was this row so it can
-- re-evaluate the alert. Returning the row rather than a count is what makes
-- "the last replica of this scene disappeared" detectable at the call site.
DELETE FROM content_replicas
WHERE scene_id = $1 AND hosting_instance_id = $2
RETURNING *;

-- name: SetPreservationPolicy :one
-- Upsert: a policy is a current configuration, not a history of configurations.
-- §7.3's "operators set global defaults" is a present-tense statement.
INSERT INTO preservation_policies (
    instance_id, min_replicas, max_replicas,
    storage_budget_bytes, bandwidth_budget_bytes, retention_days, overrides
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (instance_id)
DO UPDATE SET min_replicas = EXCLUDED.min_replicas,
              max_replicas = EXCLUDED.max_replicas,
              storage_budget_bytes = EXCLUDED.storage_budget_bytes,
              bandwidth_budget_bytes = EXCLUDED.bandwidth_budget_bytes,
              retention_days = EXCLUDED.retention_days,
              overrides = EXCLUDED.overrides,
              updated_at = now()
RETURNING *;

-- name: GetPreservationPolicy :one
-- The instance's OWN row, overrides NOT applied. Read by the policy editor and by
-- the operator surface, where the point is to show what is configured rather than
-- what is effective.
--
-- Returns no row for an instance with no policy, which the service turns into the
-- documented defaults -- never into "no policy, so exempt".
SELECT * FROM preservation_policies WHERE instance_id = $1;

-- name: GetEffectiveMinReplicas :one
-- §4.1's precedence, resolved IN SQL.
--
-- The per-scene override wins if present, else the instance minimum, else the
-- documented default of 3. The COALESCE chain is the precedence rule: the most
-- specific wins, and it is written once, here, rather than in every caller.
--
-- A missing instance row is not an error and not zero. An instance with no policy
-- row is an instance using the defaults, and §7.3's "a scene is hosted on at least
-- three instances" is a mesh-wide floor expressed as a default. Returning 0 would
-- exempt an unconfigured instance from every preservation alert in the mesh --
-- which is the shape of R074's hardcoded schemaVersion: nothing is applied and
-- nothing reports an error.
--
-- The JSONB path lookup: overrides -> entity kind -> entity id -> min_replicas.
-- The (->) operator returns NULL for a missing key rather than erroring, so a
-- policy with overrides for other entities resolves to the default rather than to
-- an exception.
-- The ::int CASTS on the override term are load-bearing, and were found by the
-- integration test rather than by inspection: the #> and -> operators return
-- jsonb, and COALESCE requires its arguments to share a type, so
-- COALESCE(jsonb, integer, 3) fails with
--
--   ERROR: COALESCE types jsonb and integer cannot be matched
--
-- A jsonb number is not an integer to Postgres even when it reads as one. The
-- cast also means a malformed override (a STRING where a number belongs) is a
-- cast error rather than a silent 0, which would read as "host nothing" and
-- exempt the scene from preservation.
SELECT COALESCE(
    ((SELECT (p.overrides #> '{scenes}' #> ARRAY[$2::text]) -> 'min_replicas'
       FROM preservation_policies p
      WHERE p.instance_id = $1
        AND p.overrides #> '{scenes}' #> ARRAY[$2::text] ? 'min_replicas')::int),
    (SELECT p.min_replicas
       FROM preservation_policies p
      WHERE p.instance_id = $1),
    3
) AS min_replicas;

-- name: GetOverrideMinReplicas :one
-- The override alone, or no row. Used by the precedence test to prove the two
-- sources can disagree, which is the only way "the override wins" is observable.
SELECT ((p.overrides #> '{scenes}' #> ARRAY[$2::text]) -> 'min_replicas')::int AS min_replicas
FROM preservation_policies p
WHERE p.instance_id = $1
  AND p.overrides #> '{scenes}' #> ARRAY[$2::text] ? 'min_replicas';

-- name: RaisePreservationAlert :one
-- §7.18.2's alert. Idempotent per open alert for a scene: the partial unique index
-- refuses a second OPEN alert, so a check that runs on a timer and finds the same
-- endangered scene does not create a queue of duplicates.
--
-- ON CONFLICT updates the count and severity rather than doing nothing: the count
-- is the evidence an operator reads, and a second observation of a WORSE state
-- must be recorded or the alert understates the risk.
INSERT INTO preservation_alerts (scene_id, severity, replica_count)
VALUES ($1, $2, $3)
ON CONFLICT (scene_id) WHERE resolved_at IS NULL
DO UPDATE SET replica_count = EXCLUDED.replica_count,
              severity = EXCLUDED.severity
RETURNING *;

-- name: ResolvePreservationAlert :execrows
-- Idempotent: an already-resolved alert stays resolved at its FIRST resolution
-- time, for the same reason RevokeAttestation is idempotent. Returning the row
-- count lets the caller tell "resolved" from "was already resolved".
UPDATE preservation_alerts
SET resolved_at = now()
WHERE scene_id = $1 AND resolved_at IS NULL;

-- name: GetOpenAlertForScene :one
SELECT * FROM preservation_alerts
WHERE scene_id = $1 AND resolved_at IS NULL;

-- name: ListOpenAlerts :many
-- The allocation queue, oldest first: §7.18.2 promotes an endangered scene to the
-- TOP of every matching instance's queue, so the ordering is the requirement.
SELECT * FROM preservation_alerts
WHERE resolved_at IS NULL
ORDER BY created_at ASC;

-- name: ListAlertHistoryForScene :many
-- Every alert for a scene, resolved included. The audit read: "how often does this
-- instance drop content" is unanswerable if resolution deletes the row.
SELECT * FROM preservation_alerts
WHERE scene_id = $1 ORDER BY created_at DESC;
