-- Storage allocation queries. Phase 4 Step 6 (SPEC §7.18.3).
--
-- §7.18.3 keeps an allocation log "so operators can audit and tune what was
-- placed and why", so these are the two reads that make tuning possible: the
-- per-instance audit, and the score-ranked placement list.

-- name: RecordAllocation :one
-- One placement, with its breakdown and the reason for it.
--
-- NOT an upsert: a scene is placed once, and a second placement of the same scene
-- on the same instance would be two rows describing one fact. The (scene,
-- instance) pair is therefore unique below, so a retry of the scheduler's write
-- updates the existing row rather than inflating the log -- and the score is
-- overwritten with it, because the score is a property of the placement as
-- recorded, not a history of what the scheduler once thought.
INSERT INTO storage_allocations (
    instance_id, scene_id, score, score_breakdown, reason
)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (instance_id, scene_id)
DO UPDATE SET score = EXCLUDED.score,
              score_breakdown = EXCLUDED.score_breakdown,
              reason = EXCLUDED.reason,
              allocated_at = now()
RETURNING *;

-- name: ListAllocationsForInstance :many
-- The audit read: what has this instance placed, newest first.
SELECT * FROM storage_allocations
WHERE instance_id = $1
ORDER BY allocated_at DESC;

-- name: ListAllocationsByScore :many
-- The tuning read: the highest-scoring placements, for "the scheduler is placing
-- X and not Y, why". Ordered by score DESC because the ranking IS the score.
SELECT * FROM storage_allocations
ORDER BY score DESC, allocated_at DESC
LIMIT $1;

-- name: GetAllocation :one
SELECT * FROM storage_allocations WHERE id = $1;

-- name: IsSceneAllocatedHere :one
-- Whether a scene is already placed on an instance. The scheduler's idempotence
-- check: allocating a scene that is already here would consume capacity for
-- content this instance already has.
SELECT EXISTS (
    SELECT 1 FROM storage_allocations
    WHERE instance_id = $1 AND scene_id = $2
) AS allocated;

-- name: CountAllocationsForInstance :one
-- How much this instance has placed, for the capacity path.
SELECT count(*) AS allocations FROM storage_allocations WHERE instance_id = $1;

-- name: SetAllocationPreference :one
-- §7.18.3: "Users may submit allocation preferences, which enter the scoring as
-- an INPUT rather than an override." Upsert, so a user revising their weights
-- replaces them -- accumulating rows would make a user's total influence grow
-- with every edit, which is the override arriving through the back door.
INSERT INTO allocation_preferences (user_id, instance_id, signal_weights)
VALUES ($1, $2, $3)
ON CONFLICT (user_id, instance_id)
DO UPDATE SET signal_weights = EXCLUDED.signal_weights,
              updated_at = now()
RETURNING *;

-- name: GetAllocationPreference :one
SELECT * FROM allocation_preferences
WHERE user_id = $1 AND instance_id = $2;

-- name: ListAllocationPreferencesForInstance :many
-- Every preference signal this instance is scoring against. Read by the
-- scheduler, not by a user-facing surface: the point is to aggregate them as
-- inputs, and a per-user read would let one user's weights be applied alone.
SELECT * FROM allocation_preferences
WHERE instance_id = $1
ORDER BY user_id;

-- name: DeleteAllocationPreference :execrows
-- Withdrawing a preference. NOT the same as setting every weight to zero: a zero
-- weight is a statement that the signal does not matter to this user, and
-- deleting says they no longer have an opinion. Both are legitimate, so the
-- difference is preserved rather than collapsed.
DELETE FROM allocation_preferences
WHERE user_id = $1 AND instance_id = $2;
