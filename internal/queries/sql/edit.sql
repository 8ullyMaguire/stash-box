-- Edit queries

-- name: CreateEdit :one
INSERT INTO edits (
    id, user_id, target_type, operation, data, votes, status, applied, bot,
    created_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now())
RETURNING *;

-- name: UpdateEdit :one
UPDATE edits 
SET data = $2, votes = $3,
    status = $4, applied = $5, closed_at = $6, update_count = $7, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeleteEdit :exec
DELETE FROM edits WHERE id = $1;

-- name: FindEdit :one
SELECT * FROM edits WHERE id = $1;

-- name: CancelUserEdits :exec
UPDATE edits SET status = 'CANCELED', updated_at = NOW() WHERE user_id = $1;

-- name: FindPendingPerformerCreation :many
SELECT * FROM edits
WHERE status = 'PENDING'
AND target_type = 'PERFORMER'
AND (
    (sqlc.narg('name')::text IS NOT NULL AND data->'new_data'->>'name' = sqlc.narg('name'))
    OR
    (sqlc.narg('urls')::text[] IS NOT NULL AND jsonb_exists_any(jsonb_path_query_array(data, '$.new_data.added_urls[*].url'), sqlc.narg('urls')))
);

-- name: FindPendingSceneCreation :many
SELECT * FROM edits
WHERE status = 'PENDING'
AND target_type = 'SCENE'
AND (
    (sqlc.narg('title')::text IS NOT NULL AND sqlc.narg('studio_id')::uuid IS NOT NULL
     AND data->'new_data'->>'title' = sqlc.narg('title')
     AND (data->'new_data'->>'studio_id')::uuid = sqlc.narg('studio_id'))
    OR
    (sqlc.narg('hashes')::text[] IS NOT NULL AND jsonb_exists_any(jsonb_path_query_array(data, '$.new_data.added_fingerprints[*].hash'), sqlc.narg('hashes')))
);

-- name: GetEditsByPerformer :many
SELECT e.* FROM edits e
JOIN performer_edits pe ON e.id = pe.edit_id
WHERE pe.performer_id = $1
ORDER BY e.created_at DESC;

-- name: GetEditsByStudio :many
SELECT e.* FROM edits e
JOIN studio_edits se ON e.id = se.edit_id
WHERE se.studio_id = $1
ORDER BY e.created_at DESC;

-- name: CreateTagEdit :exec
INSERT INTO tag_edits (edit_id, tag_id) VALUES ($1, $2);

-- name: CreateStudioEdit :exec
INSERT INTO studio_edits (edit_id, studio_id) VALUES ($1, $2);

-- name: CreateSceneEdit :exec
INSERT INTO scene_edits (edit_id, scene_id) VALUES ($1, $2);

-- name: CreatePerformerEdit :exec
INSERT INTO performer_edits (edit_id, performer_id) VALUES ($1, $2);

-- Retarget PENDING performer edits from a merged-away performer to the merge survivor.
--
-- Issue #943: a merge soft-deletes the source and adds a redirect, but edits still
-- pointing at the source are left addressing a deleted entity. They can never be
-- applied and never show up under the surviving performer's edit list.
--
-- The target lives in performer_edits, not on edits, so this rewrites the join row.
-- Only PENDING is touched: an edit that already reached ACCEPTED/REJECTED has a
-- verdict whose meaning must not change under the author or voters, and rewriting
-- it would silently re-attribute history.
--
-- Returns the number of rows retargeted so callers can log the effect.
-- name: UpdatePendingPerformerEditsTarget :execrows
UPDATE performer_edits pe
SET performer_id = sqlc.arg(new_id)
FROM edits e
WHERE e.id = pe.edit_id
  AND pe.performer_id = sqlc.arg(old_id)
  AND e.status = 'PENDING';

-- name: UpdatePendingSceneEditsTarget :execrows
UPDATE scene_edits se
SET scene_id = sqlc.arg(new_id)
FROM edits e
WHERE e.id = se.edit_id
  AND se.scene_id = sqlc.arg(old_id)
  AND e.status = 'PENDING';

-- name: UpdatePendingStudioEditsTarget :execrows
UPDATE studio_edits se
SET studio_id = sqlc.arg(new_id)
FROM edits e
WHERE e.id = se.edit_id
  AND se.studio_id = sqlc.arg(old_id)
  AND e.status = 'PENDING';

-- name: UpdatePendingTagEditsTarget :execrows
UPDATE tag_edits te
SET tag_id = sqlc.arg(new_id)
FROM edits e
WHERE e.id = te.edit_id
  AND te.tag_id = sqlc.arg(old_id)
  AND e.status = 'PENDING';

-- name: GetEditsByTag :many
SELECT e.* FROM edits e
JOIN tag_edits te ON e.id = te.edit_id
WHERE te.tag_id = $1
ORDER BY e.created_at DESC;

-- name: GetEditsBySceneIds :many
-- Get edits for multiple scenes
SELECT se.scene_id, sqlc.embed(e) FROM edits e
JOIN scene_edits se ON e.id = se.edit_id
WHERE se.scene_id = ANY(sqlc.arg(scene_ids)::UUID[])
ORDER BY e.created_at DESC;

-- Edit comments

-- name: CreateEditComment :one
-- #3: `reject_reason` classifies a rejection. NULLABLE and passed as NULL for an ordinary comment, so a
-- comment that is not a rejection stores NULL rather than a placeholder value -- "this is not a
-- rejection" and "the author could not be bothered to pick one" are different states and the column has
-- to be able to say so.
--
-- `sqlc.arg` rather than a positional column, because the column is nullable and the Go caller has a
-- *string. `RETURNING *` then hands back the value that was actually stored.
INSERT INTO edit_comments (id, edit_id, user_id, text, created_at, reject_reason)
VALUES ($1, $2, $3, $4, NOW(), sqlc.narg('reject_reason')::VARCHAR)
RETURNING *;

-- name: GetEditComments :many
SELECT * FROM edit_comments WHERE edit_id = $1 ORDER BY created_at ASC;

-- name: FindEditComment :one
SELECT * FROM edit_comments WHERE id = $1;

-- name: GetPrimaryEditCommentID :one
SELECT id FROM edit_comments WHERE edit_id = $1 ORDER BY created_at ASC, id ASC LIMIT 1;

-- name: UpdateEditCommentText :one
UPDATE edit_comments SET text = $2, updated_at = NOW() WHERE id = $1 RETURNING *;

-- name: SetEditCommentHidden :one
UPDATE edit_comments SET is_hidden = $2 WHERE id = $1 RETURNING *;

-- Edit votes

-- name: CreateEditVote :exec
INSERT INTO edit_votes (edit_id, user_id, vote, created_at) VALUES ($1, $2, $3, NOW())
ON CONFLICT(edit_id, user_id)
DO UPDATE SET (vote, created_at) = ($3, NOW());

-- name: GetEditVotes :many
SELECT * FROM edit_votes WHERE edit_id = $1;

-- name: GetEditVotesByEditIDs :many
SELECT * FROM edit_votes WHERE edit_id = ANY(sqlc.arg(edit_ids)::UUID[]);

-- name: ResetVotes :exec
UPDATE edit_votes
SET vote = 'ABSTAIN'
WHERE edit_id = $1;

-- URL merging queries for edits

-- Drop any URL whose site no longer exists.
--
-- This is the #621 fix. current_urls is safe already: scene_urls/performer_urls/
-- studio_urls carry a foreign key to sites, so deleting a site cascades the
-- join rows away. But added_urls is read straight out of the edit's JSON
-- payload, which is not a foreign key and is not cascaded -- a site deleted
-- after the edit was filed left a dangling site_id behind.
--
-- The dangling id then reached URL.site, which the schema declares non-null
-- (`site: Site!`), so the dataloader's nil became a GraphQL null-in-non-null
-- error and the whole /edits page failed to render -- one bad row taking out
-- every edit on the page. URL.type additionally dereferenced the nil site
-- without a check.
--
-- Filtering here rather than relaxing the schema to `site: Site` is
-- deliberate: the frontend's URLFragment requires site { id name icon
-- category { ... } } to render a row at all, so a null site would not fix the
-- page, it would trade a loud failure for blank or broken rows. A URL whose
-- site is gone has no site to render, so it does not belong in the list.
-- name: GetMergedURLsForEdit :many
-- result: URL
-- Gets current URLs for target entity and merges with edit's added_urls/removed_urls
WITH current_urls AS (
    SELECT su.url, su.site_id FROM edits e
    JOIN scene_edits se ON e.id = se.edit_id 
    JOIN scene_urls su ON se.scene_id = su.scene_id
    WHERE e.id = $1 AND e.target_type = 'SCENE'
    UNION ALL
    SELECT pu.url, pu.site_id FROM edits e  
    JOIN performer_edits pe ON e.id = pe.edit_id
    JOIN performer_urls pu ON pe.performer_id = pu.performer_id  
    WHERE e.id = $1 AND e.target_type = 'PERFORMER'
    UNION ALL
    SELECT stu.url, stu.site_id FROM edits e
    JOIN studio_edits ste ON e.id = ste.edit_id
    JOIN studio_urls stu ON ste.studio_id = stu.studio_id
    WHERE e.id = $1 AND e.target_type = 'STUDIO'
),
removed_urls AS (
    SELECT
        elem->>'url' AS url,
        (elem->>'site_id')::uuid AS site_id
    FROM edits, jsonb_array_elements(COALESCE(data->'new_data'->'removed_urls', '[]'::jsonb)) AS elem
    WHERE id = $1
),
added_urls AS (
    SELECT
        elem->>'url' AS url,
        (elem->>'site_id')::uuid AS site_id
    FROM edits, jsonb_array_elements(COALESCE(data->'new_data'->'added_urls', '[]'::jsonb)) AS elem
    WHERE id = $1
),
final_urls AS (
    SELECT url, site_id FROM current_urls
    WHERE (url, site_id) NOT IN (SELECT url, site_id FROM removed_urls)
    UNION
    SELECT url, site_id FROM added_urls
)
SELECT DISTINCT final_urls.url, final_urls.site_id FROM final_urls
JOIN sites s ON s.id = final_urls.site_id
ORDER BY final_urls.url;

-- name: GetImagesForEdit :many
-- Gets current images for target entity and merges with edit's added_images/removed_images
WITH edit AS (
  SELECT * FROM edits WHERE edits.id = $1
), current_images AS (
    SELECT si.image_id FROM edit e
    JOIN scene_edits se ON e.id = se.edit_id
    JOIN scene_images si ON se.scene_id = si.scene_id
    UNION ALL
    SELECT pi.image_id FROM edit e
    JOIN performer_edits pe ON e.id = pe.edit_id
    JOIN performer_images pi ON pe.performer_id = pi.performer_id
    UNION ALL
    SELECT sti.image_id FROM edit e
    JOIN studio_edits ste ON e.id = ste.edit_id
    JOIN studio_images sti ON ste.studio_id = sti.studio_id
),
removed_images AS (
    SELECT jsonb_array_elements_text(COALESCE(data->'new_data'->'removed_images', '[]'::jsonb))::uuid AS image_id
    FROM edit
),
added_images AS (
    SELECT jsonb_array_elements_text(COALESCE(data->'new_data'->'added_images', '[]'::jsonb))::uuid AS image_id
    FROM edit
),
final_images AS (
    SELECT image_id FROM current_images
    WHERE image_id NOT IN (SELECT image_id FROM removed_images)
    UNION
    SELECT image_id FROM added_images
)
SELECT i.* FROM final_images fi
JOIN images i ON fi.image_id = i.id
ORDER BY i.id;

-- name: GetEditTargetID :one
SELECT CASE e.target_type
            WHEN 'SCENE' THEN se.scene_id
            WHEN 'PERFORMER' THEN pe.performer_id
            WHEN 'STUDIO' THEN ste.studio_id
            WHEN 'TAG' THEN te.tag_id
       END::UUID AS id, e.target_type
FROM edits e
LEFT JOIN scene_edits se ON e.id = se.edit_id
LEFT JOIN performer_edits pe ON e.id = pe.edit_id
LEFT JOIN studio_edits ste ON e.id = ste.edit_id
LEFT JOIN tag_edits te ON e.id = te.edit_id
WHERE e.id = $1;

-- name: GetEditPerformerAliases :many
WITH edit AS (
  SELECT * FROM edits WHERE id = $1
)
(
  SELECT alias
  FROM edit E
  JOIN performer_edits PE ON E.id = PE.edit_id
  JOIN performer_aliases PA ON PE.performer_id = PA.performer_id
  EXCEPT
  SELECT jsonb_array_elements_text(COALESCE(data->'new_data'->'removed_aliases', '[]'::jsonb)) AS alias FROM edit
)
UNION
SELECT jsonb_array_elements_text(COALESCE(data->'new_data'->'added_aliases', '[]'::jsonb)) AS alias FROM edit;

-- name: GetEditPerformerTattoos :many
WITH edit AS (
  SELECT * FROM edits WHERE id = $1
),
current_tattoos AS (
    SELECT location, description
    FROM edit E
    JOIN performer_edits PE ON E.id = PE.edit_id
    JOIN performer_tattoos PT ON PE.performer_id = PT.performer_id
),
removed_tattoos AS (
    SELECT
        elem->>'location' AS location,
        elem->>'description' AS description
    FROM edit, jsonb_array_elements(COALESCE(data->'new_data'->'removed_tattoos', '[]'::jsonb)) AS elem
),
added_tattoos AS (
    SELECT
        elem->>'location' AS location,
        elem->>'description' AS description
    FROM edit, jsonb_array_elements(COALESCE(data->'new_data'->'added_tattoos', '[]'::jsonb)) AS elem
),
final_tattoos AS (
    SELECT * FROM current_tattoos
    EXCEPT
    SELECT * FROM removed_tattoos
    UNION
    SELECT * FROM added_tattoos
)
SELECT DISTINCT location, description FROM final_tattoos;

-- name: GetEditPerformerPiercings :many
WITH edit AS (
  SELECT * FROM edits WHERE id = $1
),
current_piercings AS (
    SELECT location, description
    FROM edit E
    JOIN performer_edits PE ON E.id = PE.edit_id
    JOIN performer_piercings PP ON PE.performer_id = PP.performer_id
),
removed_piercings AS (
    SELECT
        elem->>'location' AS location,
        elem->>'description' AS description
    FROM edit, jsonb_array_elements(COALESCE(data->'new_data'->'removed_piercings', '[]'::jsonb)) AS elem
),
added_piercings AS (
    SELECT
        elem->>'location' AS location,
        elem->>'description' AS description
    FROM edit, jsonb_array_elements(COALESCE(data->'new_data'->'added_piercings', '[]'::jsonb)) AS elem
),
final_piercings AS (
    SELECT * FROM current_piercings
    EXCEPT
    SELECT * FROM removed_piercings
    UNION
    SELECT * FROM added_piercings
)
SELECT DISTINCT location, description FROM final_piercings;

-- name: GetMergedTagsForEdit :many
-- Gets current tags for target entity and merges with edit's added_tags/removed_tags
WITH edit AS (
  SELECT * FROM edits WHERE edits.id = $1
), current_tags AS (
    SELECT st.tag_id FROM edit e
    JOIN scene_edits se ON e.id = se.edit_id
    JOIN scene_tags st ON se.scene_id = st.scene_id
    WHERE e.target_type = 'SCENE'
),
removed_tags AS (
    SELECT jsonb_array_elements_text(COALESCE(data->'new_data'->'removed_tags', '[]'::jsonb))::uuid AS tag_id
    FROM edit
),
added_tags AS (
    SELECT jsonb_array_elements_text(COALESCE(data->'new_data'->'added_tags', '[]'::jsonb))::uuid AS tag_id
    FROM edit
),
final_tags AS (
    SELECT tag_id FROM current_tags
    EXCEPT
    SELECT tag_id FROM removed_tags
    UNION
    SELECT tag_id FROM added_tags
)
SELECT t.* FROM final_tags ft
JOIN tags t ON ft.tag_id = t.id
WHERE t.deleted = FALSE
ORDER BY t.name;

-- name: GetMergedPerformersForEdit :many
-- Gets current performers for target entity and merges with edit's added_performers/removed_performers
WITH edit AS (
  SELECT * FROM edits WHERE edits.id = $1
), current_performers AS (
    SELECT sp.performer_id, sp."as" FROM edit e
    JOIN scene_edits se ON e.id = se.edit_id
    JOIN scene_performers sp ON se.scene_id = sp.scene_id
    WHERE e.target_type = 'SCENE'
),
removed_performers AS (
    SELECT
        (elem->>'performer_id')::uuid AS performer_id,
        elem->>'as' AS "as"
    FROM edit, jsonb_array_elements(COALESCE(data->'new_data'->'removed_performers', '[]'::jsonb)) AS elem
),
added_performers AS (
    SELECT
        (elem->>'performer_id')::uuid AS performer_id,
        elem->>'as' AS "as"
    FROM edit, jsonb_array_elements(COALESCE(data->'new_data'->'added_performers', '[]'::jsonb)) AS elem
),
final_performers AS (
    SELECT performer_id, "as" FROM current_performers
    EXCEPT
    SELECT performer_id, "as" FROM removed_performers
    UNION
    SELECT performer_id, "as" FROM added_performers
)
SELECT sqlc.embed(p), fp."as" FROM final_performers fp
JOIN performers p ON fp.performer_id = p.id
WHERE p.deleted = FALSE
ORDER BY p.name;

-- name: GetMergedStudioAliasesForEdit :many
-- Gets current aliases for target studio entity and merges with edit's added_aliases/removed_aliases
WITH edit AS (
  SELECT * FROM edits WHERE id = $1
)
(
  SELECT alias
  FROM edit E
  JOIN studio_edits SE ON E.id = SE.edit_id
  JOIN studio_aliases SA ON SE.studio_id = SA.studio_id
  WHERE E.target_type = 'STUDIO'
  EXCEPT
  SELECT jsonb_array_elements_text(COALESCE(data->'new_data'->'removed_aliases', '[]'::jsonb)) AS alias FROM edit
)
UNION
SELECT jsonb_array_elements_text(COALESCE(data->'new_data'->'added_aliases', '[]'::jsonb)) AS alias FROM edit;

-- name: GetMergedTagAliasesForEdit :many
-- Gets current aliases for target tag entity and merges with edit's added_aliases/removed_aliases
WITH edit AS (
  SELECT * FROM edits WHERE id = $1
)
(
  SELECT alias
  FROM edit E
  JOIN tag_edits TE ON E.id = TE.edit_id
  JOIN tag_aliases TA ON TE.tag_id = TA.tag_id
  EXCEPT
  SELECT jsonb_array_elements_text(COALESCE(data->'new_data'->'removed_aliases', '[]'::jsonb)) AS alias FROM edit
)
UNION
SELECT jsonb_array_elements_text(COALESCE(data->'new_data'->'added_aliases', '[]'::jsonb)) AS alias FROM edit;

-- name: FindCompletedEdits :many
-- Returns pending edits past either voting deadline, along with the tallies needed to
-- decide their outcome in Go. The `votes` column is unusable here: a net score cannot tell
-- a unanimous result apart from a contested one adding up to the same number.
SELECT sqlc.embed(E), V.accept_count, V.reject_count,
    COALESCE(E.updated_at, E.created_at) <= (now()::timestamp - (INTERVAL '1 second' * sqlc.arg('voting_period'))) AS full_period_elapsed,
    COALESCE(E.updated_at, E.created_at) <= (now()::timestamp - (INTERVAL '1 second' * sqlc.arg('minimum_voting_period'))) AS min_period_elapsed
FROM edits E
CROSS JOIN LATERAL (
    SELECT
        COUNT(*) FILTER (WHERE vote = 'ACCEPT') AS accept_count,
        COUNT(*) FILTER (WHERE vote = 'REJECT') AS reject_count
    FROM edit_votes WHERE edit_id = E.id
) V
WHERE E.status = 'PENDING'
AND (
    COALESCE(E.updated_at, E.created_at) <= (now()::timestamp - (INTERVAL '1 second' * sqlc.arg('voting_period')))
    OR
    COALESCE(E.updated_at, E.created_at) <= (now()::timestamp - (INTERVAL '1 second' * sqlc.arg('minimum_voting_period')))
);

-- name: GetEditsByIds :many
SELECT * FROM edits WHERE id = ANY($1::UUID[]);

-- name: GetEditCommentsByIds :many
SELECT * FROM edit_comments WHERE id = ANY($1::UUID[]);

-- name: UpdateEditData :one
UPDATE edits SET data = $2, updated_at = now() WHERE id = $1 RETURNING *;

-- name: ResolveEntityTypes :many
-- Resolves a set of UUIDs to the type of entity they belong to, used to turn
-- bare UUIDs in comments into links.
SELECT id, 'PERFORMER'::TEXT AS entity_type FROM performers WHERE id = ANY(sqlc.arg(ids)::UUID[])
UNION ALL
SELECT id, 'SCENE'::TEXT FROM scenes WHERE id = ANY(sqlc.arg(ids)::UUID[])
UNION ALL
SELECT id, 'STUDIO'::TEXT FROM studios WHERE id = ANY(sqlc.arg(ids)::UUID[])
UNION ALL
SELECT id, 'TAG'::TEXT FROM tags WHERE id = ANY(sqlc.arg(ids)::UUID[]);

-- name: CountPendingSceneEdits :one
-- The "N pending edits" banner for a SCENE (SPEC §7.26 phase B, #2). Read-only; no migration,
-- because the target is already a join table and `scene_edits_scene_idx` is already indexed.
--
-- `status = 'PENDING'` and not `status <> 'REJECTED'`: a pending edit is one state, and an
-- open-ended filter will start counting CANCELED edits the day anyone cancels one. A banner that
-- over-counts teaches people to ignore it, which is worse than no banner.
SELECT count(*)::INT
FROM edits e
JOIN scene_edits se ON se.edit_id = e.id
WHERE se.scene_id = $1
  AND e.status = 'PENDING';

-- name: CountPendingPerformerEdits :one
-- The banner for a PERFORMER. See CountPendingSceneEdits for the reasoning; it is identical and
-- deliberately not generalised, because a single query over all four target types would have to
-- LEFT JOIN four tables and could count one edit against several entities.
SELECT count(*)::INT
FROM edits e
JOIN performer_edits pe ON pe.edit_id = e.id
WHERE pe.performer_id = $1
  AND e.status = 'PENDING';

-- name: CountPendingStudioEdits :one
-- The banner for a STUDIO. See CountPendingSceneEdits.
SELECT count(*)::INT
FROM edits e
JOIN studio_edits ste ON ste.edit_id = e.id
WHERE ste.studio_id = $1
  AND e.status = 'PENDING';

-- name: CountPendingTagEdits :one
-- The banner for a TAG. See CountPendingSceneEdits.
SELECT count(*)::INT
FROM edits e
JOIN tag_edits te ON te.edit_id = e.id
WHERE te.tag_id = $1
  AND e.status = 'PENDING';

-- name: CountPendingEditsByUserAndTarget :one
-- The banner INSIDE THE FORM, which is a different question from the entity page's.
--
-- "This author already has N pending edits on this scene" is about the work that would be
-- ADDITIONAL, whereas the entity page's count is about the queue. They are deliberately separate
-- numbers rather than one field with two meanings: an author with two of their own pending edits on
-- a scene that has eight pending from everyone else needs to see both, and a client that tried to
-- derive one from the other would be wrong in a way that is hard to notice.
--
-- `user_id` is nullable in the schema, and `= NULL` is never true, so an edit with no author is
-- excluded from the author's own count. That is correct: the form is asking what THIS user has
-- outstanding, and an edit with no author is not theirs.
SELECT count(*)::INT
FROM edits e
JOIN scene_edits se ON se.edit_id = e.id
WHERE se.scene_id = $1
  AND e.user_id = $2
  AND e.status = 'PENDING';

-- name: CountPendingEditsByUser :one
-- How many PENDING edits one author has outstanding, across EVERY entity type (SPEC §7.26 #17).
--
-- The remaining-update quota's denominator. `target_type` partitions the rows and is deliberately
-- NOT filtered: a per-type quota is four quotas, and an author working on both scenes and
-- performers would hit a number they cannot reason about.
--
-- COUNTING `edits` DIRECTLY rather than joining the target tables. An edit has exactly one target,
-- so a join spanning all four would multiply rows and inflate the count -- a wrong number rather
-- than a slow one. Same trap as the per-entity banner counts, avoided the same way.
--
-- SERVED BY AN EXISTING COVERING INDEX: migration 68 built
-- `edits_user_id_idx ON edits (user_id) INCLUDE (status, bot)`, so the leading column filters by
-- author and `status` rides along in the index payload. No migration, and the count never touches
-- the heap.
--
-- `user_id = $1` excludes an authorless edit, which is correct: `edits.user_id` is nullable, and an
-- edit with no author is nobody's outstanding work. It is still on the entity's queue, which is what
-- the per-entity banner counts.
SELECT count(*)::INT
FROM edits e
WHERE e.user_id = $1
  AND e.status = 'PENDING';
