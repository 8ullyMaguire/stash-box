-- Lint detectors (SPEC §7.24.4): named queries emitting quest candidates.
--
-- Each query returns the same five columns, because the detector registry in
-- internal/service/lint scans one row shape regardless of which detector ran:
--
--   id, entity_type, entity_id, collides_with, detail
--
-- Returning the PAIR is what makes a collision symmetric. A detector that returned only
-- one side would make the other performer invisible to the query that dismisses the
-- finding, and "A collides into B" is not a relationship these entities have.


-- name: DetectAliasCollisions :many
--
-- ALIAS COLLISIONS, and the normalisation is the entire subtlety.
--
-- performer_aliases' uniqueness is (performer_id, alias) and it is CASE SENSITIVE: no
-- citext, no LOWER() index, migration 01 is plain varchar. Meanwhile the search path
-- normalises with strings.ToLower (internal/service/performer/service.go:401). So
-- 'Jane Doe' and 'jane doe' are different ROWS and the same STRING to anyone looking a
-- performer up.
--
-- A detector comparing bytes would therefore report no collision on precisely the pairs
-- that matter most -- two people the archive cannot tell apart in search, differing only
-- in capitalisation. Hence lower() on both sides of the join.
--
-- b.performer_id <> a.performer_id is what excludes the SELF-collision: one performer can
-- hold both capitalisations of their own name, and that is a data-quality nit worth a
-- cleanup, not a "possible duplicate of yourself" quest. lint_quests_no_self_collision
-- refuses it at the schema too, but a detector that emitted it would put a nonsense
-- finding in a curator's queue first and be refused second.
--
-- The redundant-looking `lower(a.alias) <> lower(b.alias) IS NOT TRUE` is the
-- self-EXCLUSION at the alias level, and it is not redundant: a.performer_id <>
-- b.performer_id already removes different performers sharing one spelling, and this
-- removes a performer paired against ITSELF when both capitalisations exist. Kept as an
-- explicit predicate rather than relying on the CHECK so the reason is visible where the
-- join is written.
--
-- The trigram index on performer_aliases (22_performer_search_indexes) serves the join
-- through lower(a.alias) only if the planner can use it; on a large archive a nightly
-- full scan is expected, which is why a detector is opt-in rather than a per-request
-- query.
SELECT
    a.performer_id                                              AS id,
    'performer'::VARCHAR                                       AS entity_type,
    a.performer_id                                              AS entity_id,
    b.performer_id                                              AS collides_with,
    a.alias                                                     AS detail
FROM performer_aliases a
JOIN performer_aliases b
  ON lower(b.alias) = lower(a.alias)
 AND b.performer_id <> a.performer_id
WHERE lower(a.alias) <> lower(b.alias) IS NOT TRUE
ORDER BY lower(a.alias), a.performer_id, b.performer_id;


-- name: QueueLintFinding :exec
--
-- The dedup is ON CONFLICT DO NOTHING rather than DO UPDATE, and the reason is a
-- behaviour, not a style preference: a DISMISSED finding must stay dismissed. An upsert
-- would resurrect it into a curator's queue on the next nightly run, which is exactly the
-- defect that having no dismissal at all would have. A curator who said "these are two
-- people" has answered the question, and the nightly pass must not ask again.
--
-- The conflict target is the unique index, so the exclusion is decided by the DATABASE
-- rather than by a read-then-write race between two concurrent runs.
INSERT INTO lint_quests (id, detector, entity_type, entity_id, collides_with, detail)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (detector, entity_type, entity_id, collides_with) DO NOTHING;


-- name: CountLintFindingsForPair :one
--
-- Used by the nightly pass's own reporting, and by the test that proves a dismissed
-- finding is not re-queued. COUNT(*) rather than COUNT(id) because id is NOT NULL and the
-- difference would only show up if the column were ever relaxed.
SELECT count(*) FROM lint_quests
WHERE detector = $1 AND entity_type = $2
  AND ((entity_id = $3 AND collides_with = $4) OR (entity_id = $4 AND collides_with = $3));


-- name: GetLintQuest :one
SELECT * FROM lint_quests WHERE id = $1;


-- name: ClaimLintQuest :one
--
-- The `status = 'open'` predicate is what makes this an atomic claim rather than a
-- read-then-write. Two curators clicking the same finding at once produce one row updated
-- and one ErrNoRows, rather than two claims and a queue item nobody owns. No ORDER BY and
-- no LIMIT: the status filter IS the guard.
UPDATE lint_quests SET claimed_by = $2, status = 'claimed'
WHERE id = $1 AND status = 'open'
RETURNING *;


-- name: DismissLintQuest :one
--
-- Dismissal, not resolution, and NOT a delete. A dismissed collision is a curator's
-- judgement that two similarly-named performers are two people, and it has to outlive the
-- data it was made about -- the performers may be renamed tomorrow and the judgement
-- would still be the reason they were not merged.
--
-- The `status <> 'dismissed'` predicate makes a second dismissal a no-op rather than a
-- silent rewrite of who dismissed it, so the first curator's call is the one on record.
UPDATE lint_quests SET status = 'dismissed', claimed_by = $2
WHERE id = $1 AND status <> 'dismissed'
RETURNING *;


-- name: FindOpenLintQuests :many
--
-- The queue read, oldest first so the queue is worked in the order it was found.
-- Deliberately NOT filtering on claimed_by here: a claimed item is still open work that
-- somebody is on, and a board that hid it would show a shorter queue than exists. The
-- client distinguishes the two, as authored_quest_items' reconciliation does.
SELECT * FROM lint_quests
WHERE status = 'open'
ORDER BY created_at, id;


-- name: FindLintQuestsForEntity :many
--
-- "What has the archive flagged about THIS performer?" -- the per-entity view a curator
-- opens after being handed a finding. Both sides of the pair, because the curator is
-- looking at one performer and needs to see the collisions naming them as either side.
SELECT * FROM lint_quests
WHERE entity_type = $1 AND (entity_id = $2 OR collides_with = $2)
ORDER BY created_at DESC, id;
