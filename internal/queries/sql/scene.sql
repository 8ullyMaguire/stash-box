-- Scene queries

-- name: CreateScene :one
INSERT INTO scenes (id, title, details, date, production_date, studio_id, duration, director, code, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now(), now())
RETURNING *;

-- name: UpdateScene :one
UPDATE scenes 
SET title = $2, details = $3, date = $4, production_date = $5, studio_id = $6, 
    duration = $7, director = $8, code = $9, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeleteScene :exec
DELETE FROM scenes WHERE id = $1;

-- name: SoftDeleteScene :one
UPDATE scenes SET deleted = true, updated_at = NOW() WHERE id = $1
RETURNING *;

-- name: DeleteSceneStudios :exec
UPDATE scenes SET studio_id = NULL WHERE studio_id = $1;

-- name: UpdateSceneStudios :exec
UPDATE scenes SET studio_id = @target_id WHERE studio_id = @source_id;

-- name: FindScene :one
SELECT * FROM scenes WHERE id = $1;

-- name: GetScenes :many
SELECT * FROM scenes WHERE id = ANY($1::UUID[]) ORDER BY title;

-- name: FindExistingScenes :many
-- The pre-submit duplicate check (SPEC 7.26 phase B). Two independent routes, OR'd, because an
-- author submitting a duplicate knows ONE of these and rarely both.
--
-- ON THE DATE TERM. `scenes.date` is TEXT -- migration 42 converted it from `date` so a PARTIAL date
-- could be stored -- so this is a string comparison on values whose precision is the submitter's
-- knowledge rather than a property of the date. Plain equality would miss the exact case the check
-- exists for: one author knows the year, another the full date, and `2024-06-01` does not equal
-- `2024-06`.
--
-- So the two agree to the SHORTER of their precisions: `LEFT(a, LENGTH(shorter))` on both sides.
-- `2024-06-01` and `2024-06` agree to the month; `2024-06-01` and `2024-07-01` do not agree at all.
-- The same year alone is NOT enough -- that would call two different films of one year duplicates,
-- and a false merge is the expensive error here.
--
-- The date REFINES the title+studio route rather than standing as a third OR branch, because a date
-- is not an identifier: "same date" matches every film released that day. When the caller supplies
-- no date the check is exactly as strong as it was before, which is the right degradation.
--
-- THE `q` CTE EXISTS FOR THE CAST, and the failure it fixes is worth recording because the error
-- names a function that does not exist rather than a cast in the wrong place.
-- `LENGTH(sqlc.narg('date')::text)` is parsed as `LENGTH($3)`: the cast attaches to the PARAMETER,
-- not to the function's argument, so Postgres resolves length(integer) and fails. Binding the date
-- once in a CTE applies the cast a single time and every LENGTH and LEFT below sees text.
--
-- There was a SECOND integer leak, and it is the one that actually bit. `LEAST(LENGTH(a), LENGTH(b))`
-- already returns integer -- verified against the live schema, not assumed:
--     SELECT pg_typeof(LEAST(LENGTH('abcd'::text), LENGTH('x'::text)));   -- integer
-- so wrapping THAT in LENGTH() asks for the length of a NUMBER. The fix is to drop the outer LENGTH
-- entirely: `LENGTH(LEAST(...))::int` becomes `LEAST(...)::int`, because the LEAST result already
-- IS a character count and LEFT() wants exactly that.
--
-- Neither form reads as the fix, which is why the reasoning is here. The error names a missing
-- FUNCTION and never a mistyped cast, so the only way to find this is to ask Postgres what a
-- subexpression actually returns rather than reasoning about it.
--
-- `NULLIF(d, '')` treats an empty-string date as "not supplied", exactly as a NULL is. A form that
-- submits a blank field means it, not "a date of zero length".
WITH q AS (
  SELECT NULLIF(sqlc.narg('date')::text, '') AS d
)
SELECT * FROM scenes WHERE (
    (sqlc.narg('title')::text IS NOT NULL AND sqlc.narg('studio_id')::uuid IS NOT NULL
     AND TRIM(LOWER(title)) = TRIM(LOWER(sqlc.narg('title')))
     AND studio_id = sqlc.narg('studio_id')
     AND ((SELECT d FROM q) IS NULL
          OR LEFT(date, LEAST(LENGTH(date)::int, LENGTH((SELECT d FROM q))::int)::int)
             = LEFT((SELECT d FROM q)::text,
                    LEAST(LENGTH(date)::int, LENGTH((SELECT d FROM q))::int)::int)))
    OR
    (sqlc.narg('hashes')::BIGINT[] IS NOT NULL AND array_length(sqlc.narg('hashes')::BIGINT[], 1) > 0
     AND id IN (
        SELECT scene_id
        FROM scene_fingerprints SFP
        JOIN fingerprints FP ON SFP.fingerprint_id = FP.id
        WHERE FP.hash = ANY(sqlc.narg('hashes')::BIGINT[])
        GROUP BY scene_id
    ))
)
AND deleted = FALSE;

-- name: FindSceneByURL :many
-- The URL route of the pre-submit duplicate check, now comparing the STORED comparable form
-- (`scene_urls.normalized_url`, migration 115) against a normalised incoming url.
--
-- BOTH SIDES, and that is the whole point. Normalising only the incoming url would make legacy rows
-- STRICTLY HARDER to match: a page stored years ago as `https://x.com/p?utm_source=old` would stop
-- matching the same page submitted clean, so the change would lose matches that work today. The
-- stored side is normalised by the GENERATED column, so this predicate is a plain equality on an
-- INDEXED column -- `scene_urls_normalized_url_idx` -- rather than a scan.
--
-- The migration's own LOWER(url) index is left in place and still used by callers that want the
-- literal, case-insensitive match. This query is the duplicate check, and it wants the comparable
-- form.
--
-- The SCHEME is not normalised on either side -- `normalize_url` deliberately preserves it, and the
-- looser http-equals-https rule lives in `scene.CompareKey` in Go. So a scene submitted as `http://`
-- and one as `https://` are still two rows here. That is the safe direction: a missed merge is a
-- duplicate somebody notices, a false merge shows a real scene as a duplicate and the author may
-- merge two things. Widening this to CompareKey is a one-line change once someone wants it, and the
-- reason for the choice belongs here rather than in the reader's head.
--
-- THE INCOMING url is normalised by the CALLER, not here. `FindByURL` passes `scene.NormaliseURL`'s
-- output, NOT `CompareKey`'s. The reason is in the paragraph above and it is worth being precise
-- about, because it is the one place the two Go functions differ:
--
--   `normalize_url` (SQL) preserves the scheme, and this predicate compares a stored
--   scheme-preserving value against a caller-supplied one. So both sides keep the scheme and
--   http-vs-https does NOT match here.
--
--   `CompareKey` exists for callers that want the looser rule, and this is deliberately not one of
--   them yet. The safe direction is a missed merge: a duplicate created is a row somebody notices,
--   while a false merge shows a real scene as a duplicate and the author may merge two things.
--
--   The URL that the caller sends is normalised with `NormaliseURL`, so the two sides are computed by
--   the SAME rule -- one rule for a value we control, rather than two that agree only by test.
--
-- Widening this to `CompareKey` is a one-line change in `FindByURL` once someone wants it, and the
-- reason for not doing it now belongs here rather than in the reader's head.
SELECT S.*
FROM scenes S
JOIN scene_urls SU ON SU.scene_id = S.id
WHERE SU.normalized_url = sqlc.narg('url')
AND S.deleted = FALSE
LIMIT sqlc.arg('limit');

-- name: SearchScenes :many
-- Token-at-a-time scoring. The search term is tokenized by the caller and
-- passed as an array. Each token is scored independently against every field
-- via disjunction_max, so a token that hits several fields (e.g. a studio named
-- after its performer) only contributes from its single best field instead of
-- summing across them.
--
-- Score = coverage tier + relevance tiebreak:
--   * coverage: each distinct token that matches anywhere adds a flat 10000, so
--     a scene matching more of the query always outranks one matching fewer,
--     regardless of BM25/IDF weighting (stops a single rare token outscoring
--     several common ones).
--   * relevance: ordinary BM25 (performer-weighted) breaks ties within a tier.
-- The 10000 constant must exceed the max achievable BM25 sum; search terms are
-- short so the relevance total stays well under it.
SELECT
    scene_id,
    pdb.agg('{"value_count": {"field": "scene_id"}}') OVER () as total_count
FROM scene_search
WHERE scene_id @@@ paradedb.boolean(should =>
    ARRAY(
        SELECT paradedb.const_score(10000.0, paradedb.disjunction_max(disjuncts => ARRAY[
            paradedb.match(field => 'scene_title', value => tok),
            paradedb.match(field => 'scene_code', value => tok),
            paradedb.match(field => 'scene_date', value => tok),
            paradedb.match(field => 'performer_names', value => tok),
            paradedb.match(field => 'studio_name', value => tok),
            paradedb.match(field => 'studio_aliases', value => tok),
            paradedb.match(field => 'network_name', value => tok),
            paradedb.match(field => 'network_aliases', value => tok)
        ]))
        FROM unnest(sqlc.arg('tokens')::TEXT[]) AS tok
    ) || ARRAY(
        SELECT paradedb.disjunction_max(disjuncts => ARRAY[
            paradedb.boost(factor => 2.0, query => paradedb.match(field => 'performer_names', value => tok)),
            paradedb.match(field => 'scene_title', value => tok),
            paradedb.match(field => 'scene_code', value => tok),
            paradedb.match(field => 'scene_date', value => tok),
            paradedb.match(field => 'studio_name', value => tok),
            paradedb.match(field => 'studio_aliases', value => tok),
            paradedb.match(field => 'network_name', value => tok),
            paradedb.match(field => 'network_aliases', value => tok)
        ])
        FROM unnest(sqlc.arg('tokens')::TEXT[]) AS tok
    )
)
ORDER BY pdb.score(scene_id) DESC, scene_id
LIMIT sqlc.arg('limit') OFFSET sqlc.arg('offset');

-- name: CountScenesByPerformer :one
SELECT COUNT(*) FROM scene_performers WHERE performer_id = $1;

-- name: CountScenesByPerformerIds :many
SELECT performer_id, COUNT(*) AS scene_count
FROM scene_performers
WHERE performer_id = ANY($1::UUID[])
GROUP BY performer_id;

-- Scene fingerprints (use fingerprint.sql for most fingerprint operations)

-- name: FindScenesByFullFingerprintsWithHash :many
SELECT sqlc.embed(scenes), matches.hash FROM (
    -- Return the query phash from UNNEST so callers can route results back to
    -- the input fingerprint when distance > 0 and the stored hash differs.
    SELECT SFP.scene_id AS id, phash::BIGINT AS hash
    FROM UNNEST(sqlc.narg('phashes')::BIGINT[]) phash
    JOIN fingerprints FP ON FP.hash <@ (phash, sqlc.arg('distance')::INTEGER)
        AND FP.algorithm = 'PHASH'
    JOIN scene_fingerprints SFP ON SFP.fingerprint_id = FP.id
    WHERE sqlc.narg('phashes')::BIGINT[] IS NOT NULL AND array_length(sqlc.narg('phashes')::BIGINT[], 1) > 0
    GROUP BY SFP.scene_id, phash

    UNION

    SELECT SFP.scene_id AS id, FP.hash
    FROM scene_fingerprints SFP
    JOIN fingerprints FP ON SFP.fingerprint_id = FP.id
    WHERE FP.hash = ANY(sqlc.narg('hashes')::BIGINT[])
        AND sqlc.narg('hashes')::BIGINT[] IS NOT NULL AND array_length(sqlc.narg('hashes')::BIGINT[], 1) > 0
    GROUP BY SFP.scene_id, FP.hash
) matches
JOIN scenes ON scenes.id = matches.id AND scenes.deleted = FALSE;

-- name: FindScenesByFingerprintsExactWithHash :many
SELECT sqlc.embed(scenes), matches.hash FROM (
    SELECT SFP.scene_id AS id, FP.hash
    FROM scene_fingerprints SFP
    JOIN fingerprints FP ON SFP.fingerprint_id = FP.id
    WHERE FP.hash = ANY(sqlc.narg('hashes')::BIGINT[])
        AND sqlc.narg('hashes')::BIGINT[] IS NOT NULL AND array_length(sqlc.narg('hashes')::BIGINT[], 1) > 0
    GROUP BY SFP.scene_id, FP.hash
) matches
JOIN scenes ON scenes.id = matches.id AND scenes.deleted = FALSE;

-- Scene URLs

-- name: CreateSceneURLs :copyfrom
INSERT INTO scene_urls (scene_id, url, site_id) VALUES ($1, $2, $3);

-- name: DeleteSceneURLs :exec
DELETE FROM scene_urls WHERE scene_id = $1;

-- name: GetSceneURLs :many
SELECT url, site_id FROM scene_urls WHERE scene_id = $1;

-- Scene performers

-- name: CreateScenePerformers :copyfrom
INSERT INTO scene_performers (scene_id, performer_id, "as") VALUES ($1, $2, $3);

-- name: DeleteScenePerformers :exec
DELETE FROM scene_performers WHERE scene_id = $1;

-- name: GetScenePerformers :many
SELECT sqlc.embed(P), "as" FROM scene_performers SP JOIN performers P ON SP.performer_id = P.id WHERE scene_id = $1;

-- Scene images

-- name: DeleteSceneImages :exec
DELETE FROM scene_images WHERE scene_id = $1;

-- name: CreateSceneImages :copyfrom
INSERT INTO scene_images (scene_id, image_id) VALUES ($1, $2);

-- Scene redirects

-- name: CreateSceneRedirect :exec
INSERT INTO scene_redirects (source_id, target_id) VALUES ($1, $2);

-- name: UpdateSceneRedirects :exec
UPDATE scene_redirects SET target_id = @new_target_id WHERE target_id = @old_target_id;

-- name: FindSceneAppearancesByIds :many
-- Get performer appearances for multiple scenes
SELECT scene_id, performer_id, "as" FROM scene_performers WHERE scene_id = ANY(sqlc.arg(scene_ids)::UUID[]);

-- name: FindSceneUrlsByIds :many
-- Get URLs for multiple scenes
--
-- `SELECT scene_id, url, site_id` was a hand-written column list that silently stopped matching the
-- table once migration 115 added `scene_urls.normalized_url`: sqlc stopped inferring the table type
-- and started emitting a `FindSceneUrlsByIdsRow`, so `LoadURLs` failed to compile with a type error
-- about a struct it had never heard of. Adding a column to a table breaks every explicit column list
-- over it, and the breakage surfaces somewhere unrelated.
--
-- `SELECT *` is the fix. The generated-column value is cheap (it is STORED, so it is read, not
-- recomputed) and this query feeds a dataloader whose callers want the URL anyway.
SELECT * FROM scene_urls WHERE scene_id = ANY(sqlc.arg(scene_ids)::UUID[]);

-- name: SceneChangelog :many
-- Keyset-paginated feed of scenes changed since (since, after_id), including
-- tombstones. redirect_to is the surviving scene for merged-away scenes.
SELECT S.id, S.updated_at, S.deleted, R.target_id AS redirect_to
FROM scenes S
LEFT JOIN scene_redirects R ON R.source_id = S.id
WHERE (S.updated_at, S.id) > (sqlc.arg('since')::timestamp, sqlc.arg('after_id')::uuid)
ORDER BY S.updated_at, S.id
LIMIT sqlc.arg('limit');