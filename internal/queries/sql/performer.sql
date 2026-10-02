-- Performer queries

-- name: CreatePerformer :one
INSERT INTO performers (
    id, name, disambiguation, gender, birthdate,
    ethnicity, country, eye_color, hair_color, height, weight, cup_size,
    band_size, hip_size, waist_size, breast_type, career_start_year,
    career_end_year, deathdate, genitals, penis_length, created_at, updated_at
)
VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13,
    $14, $15, $16, $17, $18, $19, $20, $21, now(), now()
)
RETURNING *;

-- name: UpdatePerformer :one
UPDATE performers
SET name = $2, disambiguation = $3, gender = $4, birthdate = $5,
    ethnicity = $6, country = $7, eye_color = $8, hair_color = $9,
    height = $10, weight = $11, cup_size = $12, band_size = $13, hip_size = $14,
    waist_size = $15, breast_type = $16, career_start_year = $17,
    career_end_year = $18, deathdate = $19, genitals = $20, penis_length = $21,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeletePerformer :exec
DELETE FROM performers WHERE id = $1;

-- name: SoftDeletePerformer :one
UPDATE performers SET deleted = true, updated_at = NOW() WHERE id = $1
RETURNING *;

-- name: FindPerformer :one
SELECT * FROM performers WHERE id = $1;

-- name: FindPerformerWithRedirect :many
SELECT P.* FROM performers P
WHERE P.id = $1 AND P.deleted = FALSE
UNION
SELECT T.* FROM performer_redirects R
JOIN performers T ON T.id = R.target_id
WHERE R.source_id = $1 AND T.deleted = FALSE;

-- name: FindPerformersByIds :many
SELECT * FROM performers WHERE id = ANY($1::UUID[]);

-- name: FindPerformerByName :one
SELECT * FROM performers WHERE UPPER(name) = UPPER($1) AND deleted = false;

-- name: FindExistingPerformers :many
SELECT * FROM performers
WHERE (
    (sqlc.narg('name')::text IS NOT NULL AND TRIM(LOWER(name)) = TRIM(LOWER(sqlc.narg('name'))) AND
     CASE
       WHEN sqlc.narg('disambiguation')::text IS NOT NULL
       THEN TRIM(LOWER(disambiguation)) = TRIM(LOWER(sqlc.narg('disambiguation')))
       ELSE (disambiguation IS NULL OR disambiguation = '')
     END)
    OR
    (sqlc.narg('urls')::text[] IS NOT NULL AND
     id IN (
       SELECT performer_id
       FROM performer_urls
       WHERE url = ANY(sqlc.narg('urls'))
       GROUP BY performer_id
     ))
);

-- name: FindPerformersByURL :many
SELECT P.*
FROM performers P
JOIN performer_urls PU ON PU.performer_id = P.id
WHERE LOWER(PU.url) = LOWER(sqlc.narg('url'))
LIMIT sqlc.arg('limit');

-- Keep the WHERE clause in sync across SearchPerformers, CountPerformerSearchMatches,
-- and GetPerformerSearchFacets so paging, counts, and facets stay consistent.

-- name: SearchPerformers :many
SELECT performer_id
FROM performer_search
WHERE performer_id @@@ paradedb.disjunction_max(disjuncts => ARRAY[
    paradedb.boolean(
        should => ARRAY[
            paradedb.disjunction_max(disjuncts => ARRAY[
                paradedb.boost(factor => 1.5, query => paradedb.match(field => 'name', value => sqlc.arg('term')::TEXT)),
                paradedb.boost(factor => 2.0, query => (jsonb_build_object(
                    'tokenized_phrase', jsonb_build_object('field', 'name', 'phrase', sqlc.arg('term')::TEXT)
                ))::paradedb.searchqueryinput)
            ]),
            paradedb.match(field => 'disambiguation', value => sqlc.arg('term')::TEXT)
        ]
    ),
    (jsonb_build_object(
        'tokenized_phrase', jsonb_build_object('field', 'aliases', 'phrase', sqlc.arg('term')::TEXT)
    ))::paradedb.searchqueryinput
])
AND (sqlc.narg('filter_gender')::TEXT IS NULL OR gender = sqlc.narg('filter_gender')::TEXT)
ORDER BY pdb.score(performer_id) DESC, performer_id
LIMIT sqlc.arg('limit') OFFSET sqlc.arg('offset');

-- name: CountPerformerSearchMatches :one
SELECT pdb.agg('{"value_count": {"field": "performer_id"}}') AS total_count
FROM performer_search
WHERE performer_id @@@ paradedb.disjunction_max(disjuncts => ARRAY[
    paradedb.boolean(
        should => ARRAY[
            paradedb.disjunction_max(disjuncts => ARRAY[
                paradedb.boost(factor => 1.5, query => paradedb.match(field => 'name', value => sqlc.arg('term')::TEXT)),
                paradedb.boost(factor => 2.0, query => (jsonb_build_object(
                    'tokenized_phrase', jsonb_build_object('field', 'name', 'phrase', sqlc.arg('term')::TEXT)
                ))::paradedb.searchqueryinput)
            ]),
            paradedb.match(field => 'disambiguation', value => sqlc.arg('term')::TEXT)
        ]
    ),
    (jsonb_build_object(
        'tokenized_phrase', jsonb_build_object('field', 'aliases', 'phrase', sqlc.arg('term')::TEXT)
    ))::paradedb.searchqueryinput
])
AND (sqlc.narg('filter_gender')::TEXT IS NULL OR gender = sqlc.narg('filter_gender')::TEXT);

-- name: GetPerformerSearchFacets :one
SELECT pdb.agg('{"terms": {"field": "gender"}}') AS gender_facets
FROM performer_search
WHERE performer_id @@@ paradedb.disjunction_max(disjuncts => ARRAY[
    paradedb.boolean(
        should => ARRAY[
            paradedb.disjunction_max(disjuncts => ARRAY[
                paradedb.boost(factor => 1.5, query => paradedb.match(field => 'name', value => sqlc.arg('term')::TEXT)),
                paradedb.boost(factor => 2.0, query => (jsonb_build_object(
                    'tokenized_phrase', jsonb_build_object('field', 'name', 'phrase', sqlc.arg('term')::TEXT)
                ))::paradedb.searchqueryinput)
            ]),
            paradedb.match(field => 'disambiguation', value => sqlc.arg('term')::TEXT)
        ]
    ),
    (jsonb_build_object(
        'tokenized_phrase', jsonb_build_object('field', 'aliases', 'phrase', sqlc.arg('term')::TEXT)
    ))::paradedb.searchqueryinput
])
AND (sqlc.narg('filter_gender')::TEXT IS NULL OR gender = sqlc.narg('filter_gender')::TEXT);

-- Performer aliases

-- name: DeletePerformerAliases :exec
DELETE FROM performer_aliases WHERE performer_id = $1;

-- name: GetPerformerAliases :many
SELECT alias FROM performer_aliases WHERE performer_id = $1;

-- name: FindPerformerByAlias :one
SELECT p.* FROM performers p
JOIN performer_aliases pa ON p.id = pa.performer_id
WHERE UPPER(pa.alias) = UPPER($1) AND p.deleted = false;

-- Performer URLs

-- name: DeletePerformerURLs :exec
DELETE FROM performer_urls WHERE performer_id = $1;

-- name: GetPerformerURLs :many
SELECT url, site_id FROM performer_urls WHERE performer_id = $1;

-- Performer tattoos

-- name: DeletePerformerTattoos :exec
DELETE FROM performer_tattoos WHERE performer_id = $1;

-- name: GetPerformerTattoos :many
SELECT location, description FROM performer_tattoos WHERE performer_id = $1;

-- Performer piercings

-- name: DeletePerformerPiercings :exec
DELETE FROM performer_piercings WHERE performer_id = $1;

-- name: GetPerformerPiercings :many
SELECT location, description FROM performer_piercings WHERE performer_id = $1;

-- Performer redirects

-- name: CreatePerformerRedirect :exec
INSERT INTO performer_redirects (source_id, target_id) VALUES ($1, $2);

-- name: UpdatePerformerRedirects :exec
UPDATE performer_redirects SET target_id = @new_performer_id WHERE target_id = @old_performer_id;

-- Performer favorites

-- name: DeletePerformerFavorites :exec
DELETE FROM performer_favorites WHERE performer_id = $1;

-- name: ReassignPerformerFavorites :exec
UPDATE performer_favorites
   SET performer_id = @new_performer_id
   WHERE performer_favorites.performer_id = @old_performer_id
   AND user_id NOT IN (
    SELECT user_id
    FROM performer_favorites PF
    WHERE PF.performer_id = @new_performer_id
  );

-- name: CreatePerformerFavorite :exec
INSERT INTO performer_favorites (performer_id, user_id, created_at) VALUES ($1, $2, now())
ON CONFLICT (performer_id, user_id) DO NOTHING;

-- name: DeletePerformerFavorite :exec
DELETE FROM performer_favorites WHERE performer_id = $1 AND user_id = $2;

-- name: FindPerformerFavoritesByIds :many
-- Check favorite status for multiple performers for a specific user
SELECT performer_id, (performer_id IS NOT NULL)::BOOLEAN as is_favorite
FROM performer_favorites
WHERE performer_id = ANY(sqlc.arg(performer_ids)::UUID[]) AND user_id = sqlc.arg(user_id);

-- Performer images

-- name: GetPerformerImages :many
SELECT images.* FROM images
JOIN performer_images ON performer_images.image_id = images.id
WHERE performer_images.performer_id = $1;

-- name: DeletePerformerImages :exec
DELETE FROM performer_images WHERE performer_id = $1;

-- name: CreatePerformerImages :copyfrom
INSERT INTO performer_images (performer_id, image_id) VALUES ($1, $2);

-- name: CreatePerformerAliases :copyfrom
INSERT INTO performer_aliases (performer_id, alias) VALUES ($1, $2);

-- name: CreatePerformerTattoos :copyfrom
INSERT INTO performer_tattoos (performer_id, location, description) VALUES ($1, $2, $3);

-- name: CreatePerformerPiercings :copyfrom
INSERT INTO performer_piercings (performer_id, location, description) VALUES ($1, $2, $3);

-- name: CreatePerformerURLs :copyfrom
INSERT INTO performer_urls (performer_id, url, site_id) VALUES ($1, $2, $3);

-- name: SetScenePerformerAlias :exec
UPDATE scene_performers
SET "as" = $2
WHERE performer_id = $1
AND "as" IS NULL;

-- name: ClearScenePerformerAlias :exec
UPDATE scene_performers
SET "as" = NULL
WHERE performer_id = $1
AND "as" = $2;

-- name: ReassignPerformerAliases :exec
UPDATE scene_performers
SET performer_id = @new_performer_id
WHERE scene_performers.performer_id = @old_performer_id
AND scene_id NOT IN (SELECT scene_id from scene_performers sp WHERE sp.performer_id = @new_performer_id);

-- name: DeletePerformerScenes :exec
DELETE FROM scene_performers WHERE performer_id = $1;

-- name: FindMergeIDsByPerformerIds :many
-- Find merge target IDs for performers (for merges where these are sources)
SELECT source_id as performer_id, target_id as merge_id FROM performer_redirects WHERE source_id = ANY(sqlc.arg(performer_ids)::UUID[]);

-- name: FindMergeIDsBySourcePerformerIds :many
-- Find merge source IDs for performers (for merges where these are targets)
SELECT target_id as performer_id, source_id as merge_id FROM performer_redirects WHERE target_id = ANY(sqlc.arg(performer_ids)::UUID[]);

-- name: FindPerformerAliasesByIds :many
-- Get aliases for multiple performers
SELECT performer_id, alias FROM performer_aliases WHERE performer_id = ANY(sqlc.arg(performer_ids)::UUID[]);

-- name: FindPerformerTattoosByIds :many
-- Get tattoos for multiple performers
SELECT performer_id, location, description FROM performer_tattoos WHERE performer_id = ANY(sqlc.arg(performer_ids)::UUID[]);

-- name: FindPerformerPiercingsByIds :many
-- Get piercings for multiple performers
SELECT performer_id, location, description FROM performer_piercings WHERE performer_id = ANY(sqlc.arg(performer_ids)::UUID[]);

-- name: FindPerformerUrlsByIds :many
-- Get URLs for multiple performers
SELECT performer_id, url, site_id FROM performer_urls WHERE performer_id = ANY(sqlc.arg(performer_ids)::UUID[]);

-- name: PerformerChangelog :many
-- Keyset-paginated feed of performers changed since (since, after_id), including
-- tombstones. redirect_to is the surviving performer for merged-away performers.
SELECT P.id, P.updated_at, P.deleted, R.target_id AS redirect_to
FROM performers P
LEFT JOIN performer_redirects R ON R.source_id = P.id
WHERE (P.updated_at, P.id) > (sqlc.arg('since')::timestamp, sqlc.arg('after_id')::uuid)
ORDER BY P.updated_at, P.id
LIMIT sqlc.arg('limit');

-- name: FindPerformersByAlias :many
-- #90: performers whose name OR any alias matches, so an author is warned BEFORE creating a
-- collision rather than a curator being handed a quest afterwards (SPEC §7.24.4: quests cover
-- after-the-fact, not inline warnings).
--
-- UPPER() ON BOTH SIDES, and that is the whole query. `performer_aliases` uniqueness is
-- (performer_id, alias) and CASE SENSITIVE -- no citext, no LOWER() index -- while performer search
-- normalises with strings.ToLower (internal/service/performer/service.go). So 'Jane Doe' and
-- 'jane doe' are two different rows and the SAME string to anyone looking a performer up. Comparing
-- bytes would report no collision on exactly the pairs that matter most. This is the same
-- normalisation the lint detector applies, deliberately: if the two disagreed, an author would be
-- warned about a collision the curator is never told about.
--
-- THE SUBMITTED ALIASES ARE COMPARED AGAINST BOTH COLUMNS: `pa.alias` AND `p.name`. That second half
-- is not a nicety, it is the rule, and a failing test is what established it --
-- TestAnExistingNameMatchesAnAliasSubmission submits a performer's canonical name as an alias, for a
-- performer holding no aliases of its own. Comparing the submitted aliases only against `pa.alias`
-- finds nothing there, because the collision is not IN the alias column. An author who types an
-- existing performer's name into an alias field has made the same ambiguity an alias would, and that is
-- the most common way one is created in practice.
--
-- THERE IS NO NAME BRANCH HERE, and a mutation gate is what established that it must not be one. The
-- first version of this query also matched a submitted NAME against `p.name`, and the gate mutation
-- that disabled that branch left the suite green -- proving the branch contributed nothing, because
-- `FindExistingPerformers` (above) already matches a submitted name, and the service unions that result
-- in.
--
-- IT WAS ALSO WORSE THAN NEUTRAL, because it duplicated the name route BADLY. FindExistingPerformers
-- pairs the name with disambiguation: a submitted name matches only when the disambiguation matches too,
-- or when the stored disambiguation is empty. A branch comparing names ALONE would match a performer
-- whose name agrees and whose disambiguation explicitly says they are somebody else -- the case
-- disambiguation exists to express. Two performers legitimately named "Alex Smith" and distinguished as
-- "(I)" and "(II)" would both have been reported as collisions.
--
-- AN EMPTY ALIAS IS IGNORED, via NULLIF on BOTH sides. A form that submits a blank alias row means "no
-- alias", and matching on an empty string would make every performer carrying a blank alias collide
-- with every submission.
--
-- `sqlc.arg('aliases')` is a text ARRAY and the caller sends NULL rather than an empty array when it
-- has no aliases to check, so a caller with nothing to say gets a query that checks only names.
--
-- DISTINCT, because a performer with three aliases where two are submitted would otherwise come back
-- three times -- the same reason the service also dedupes by id, though only one of the two would do.
WITH submitted AS (
  SELECT UPPER(NULLIF(TRIM(x), '')) AS alias
  FROM UNNEST(sqlc.narg('aliases')::TEXT[]) AS x
)
SELECT DISTINCT p.* FROM performers p
LEFT JOIN performer_aliases pa ON pa.performer_id = p.id
WHERE p.deleted = false
  AND (
    (sqlc.narg('aliases')::TEXT[] IS NOT NULL
     AND array_length(sqlc.narg('aliases')::TEXT[], 1) > 0
     AND (
       UPPER(NULLIF(TRIM(pa.alias), '')) IN (SELECT alias FROM submitted WHERE alias IS NOT NULL)
       OR UPPER(NULLIF(TRIM(p.name), '')) IN (SELECT alias FROM submitted WHERE alias IS NOT NULL)
     ))
  );
