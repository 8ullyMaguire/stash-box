-- Queries for personal nodes and anonymity levels (Phase 4 Step 8, SPEC §7.18.5).

-- name: UpsertAnonymitySettings :one
-- §7.18.5: "Users choose an anonymity level". An upsert because a user changes
-- their level, and the row is a current setting rather than a history -- the
-- moments are kept in level_changed_at and sharing_opted_in_at, which is enough to
-- answer "when did they opt in" without keeping every intermediate level.
--
-- content_sharing is a PARAMETER and not a column default: the default FALSE lives
-- in the schema (so a row written by any writer is safe by default), and this
-- query never supplies it unless the caller asked for sharing explicitly. A query
-- that COALESCE'd it to FALSE would silently refuse an opt-in instead of
-- recording one.
INSERT INTO anonymity_settings (
    user_id, anonymity_level, content_sharing, publish_reputation_key,
    sharing_opted_in_at
)
VALUES (
    $1, $2, $3, $4,
    CASE WHEN $3 THEN NOW() ELSE NULL END
)
ON CONFLICT (user_id) DO UPDATE SET
    anonymity_level       = EXCLUDED.anonymity_level,
    content_sharing       = EXCLUDED.content_sharing,
    publish_reputation_key = EXCLUDED.publish_reputation_key,
    sharing_opted_in_at   = EXCLUDED.sharing_opted_in_at,
    -- Only bumped when the LEVEL changed. An unrelated content_sharing flip must
    -- not rewrite when the user last chose their anonymity level, or the column
    -- stops answering its question.
    level_changed_at      = CASE
                                WHEN anonymity_settings.anonymity_level IS DISTINCT FROM
                                     EXCLUDED.anonymity_level
                                THEN NOW()
                                ELSE anonymity_settings.level_changed_at
                            END,
    updated_at            = NOW()
RETURNING *;

-- name: GetAnonymitySettings :one
SELECT * FROM anonymity_settings WHERE user_id = $1;

-- name: DeleteAnonymitySettings :exec
-- There is no FK from anonymity_settings to users (a fully anonymous user has no
-- account), so the user-deletion path cannot rely on a cascade and calls this.
DELETE FROM anonymity_settings WHERE user_id = $1;

-- name: ListFederatingUsers :many
-- §7.18.5's "optional federation". Anonymous users are excluded: "fully anonymous
-- (onion-routed metadata, no account)" means not discoverable by peers, and a query
-- that listed them would be a way around the level the user chose.
--
-- Ordered by user_id, NOT by name: the discovery surface must be deterministic, or
-- two operators reading the same list see different orders and one of them is
-- wrong.
SELECT * FROM anonymity_settings
WHERE anonymity_level <> 'anonymous'
ORDER BY user_id;

-- name: ListContentSharingUsers :many
-- The incident question: "who is sharing content with the mesh". Anonymous users
-- cannot be sharing -- there is no account to attach sharing to -- so they are
-- excluded for the same reason as above.
SELECT * FROM anonymity_settings
WHERE content_sharing = TRUE
ORDER BY user_id;

-- name: UpsertStorageContribution :one
-- §7.18.5: "may contribute storage to the mesh for reputation".
--
-- An upsert on (user_id, scene_id), which is why those two partial UNIQUE indexes
-- exist. This is the GENERAL case (scene_id IS NULL), the other being the tied one
-- below.
--
-- $4 is a nullable uuid and is inserted as-is. The earlier version of this query
-- wrote NULLIF($4, '00000000-...')::uuid to let a Go caller pass the zero uuid for
-- "no scene", and sqlc generated the parameter as `Column4 interface{}` -- an
-- untyped parameter that every caller then had to get right at runtime. Letting the
-- caller pass a real NULL is both honest and typed.
--
-- This upsert works BECAUSE the target index is NULLS NOT DISTINCT (see migration
-- 102 for the measurement). Without it the ON CONFLICT below cannot match a NULL
-- key, the DO UPDATE never runs, and every revision inserts another row.
INSERT INTO storage_contributions (id, user_id, bytes_offered, scene_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (user_id, scene_id) WHERE scene_id IS NULL
DO UPDATE SET bytes_offered = EXCLUDED.bytes_offered, updated_at = NOW()
RETURNING *;

-- name: UpsertTiedStorageContribution :one
-- The scene-tied counterpart. A separate query rather than a UNION because
-- Postgres cannot infer a partial index's predicate: ON CONFLICT needs the exact
-- WHERE clause of the index it targets, and the two indexes differ only in that
-- clause.
INSERT INTO storage_contributions (id, user_id, bytes_offered, scene_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (user_id, scene_id) WHERE scene_id IS NOT NULL
DO UPDATE SET bytes_offered = EXCLUDED.bytes_offered, updated_at = NOW()
RETURNING *;

-- name: GetStorageContribution :one
-- IS NOT DISTINCT FROM, not =, because this query answers for both cases: `=`
-- against NULL yields NULL (not true), so a general contribution would never be
-- found with an equality test and would silently look absent.
SELECT * FROM storage_contributions
WHERE user_id = $1 AND scene_id IS NOT DISTINCT FROM $2;

-- name: DeleteStorageContribution :exec
DELETE FROM storage_contributions
WHERE user_id = $1 AND scene_id IS NOT DISTINCT FROM $2;

-- name: ListStorageContributionsForScene :many
-- "Which users are contributing capacity for this endangered scene" -- the question
-- §7.18.2's preservation alerts raise. Descending by capacity, then by user_id, so
-- the biggest backer is first and two equal backers are still ordered.
SELECT * FROM storage_contributions
WHERE scene_id = $1
ORDER BY bytes_offered DESC, user_id;

-- name: TotalStorageContributed :one
-- The reputation input from §7.18.5. COALESCE to 0 rather than counting NULL: a
-- user who has contributed nothing has contributed 0 bytes, and a NULL here would
-- turn every reputation computation into a null check.
SELECT COALESCE(sum(bytes_offered), 0)::bigint AS total FROM storage_contributions;

-- name: ListStorageContributors :many
SELECT * FROM storage_contributions ORDER BY user_id, scene_id;