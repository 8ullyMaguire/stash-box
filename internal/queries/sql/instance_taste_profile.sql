-- The instance finder's storage queries (SPEC §7.25.7, §7.25.8).
--
-- FOUR RULES these queries exist to enforce, all of which are easier to satisfy in SQL than to
-- re-derive in Go after the fact:
--
--   NO PAY-TO-RANK. There is no column here a listing could be ordered by to buy position. Fit is
--   computed from the taste vector, and the only tie-break is the anti-concentration slot below.
--   If a ranking column is ever added, it is the one that turns this into a marketplace.
--
--   ONLY PUBLISHED PROFILES ARE LISTED. `published_at IS NOT NULL` appears in every read that a
--   finder client can reach. An instance that computed a profile and did not opt in is invisible,
--   which is §7.25.8's "shared only on opt-in" enforced in the query rather than in a filter
--   some future caller forgets.
--
--   THE PROFILE IS AN AGGREGATE, NEVER A USER'S. Nothing here selects from a per-user taste
--   vector. `instance_taste_profile` is the only source of taste for a listing, and it is written
--   from instance-wide aggregates.
--
--   THE UNPUBLISHED ROW IS STILL READABLE BY ITS OWN INSTANCE. `GetOwnTasteProfile` deliberately
--   omits the published predicate: an operator needs to see what they computed in order to decide
--   whether to publish it.

-- name: UpsertTasteProfile :one
-- Compute or replace this instance's own profile.
--
-- The conflict target is instance_id, which is the PRIMARY KEY, so this is an upsert and not a
-- blind insert -- recomputing a profile from fresher votes is the normal case, not an error.
--
-- `published_at` is NOT set here. Publishing is a separate, explicit act: a recompute must not
-- silently make a profile public, because "I kept the numbers fresh" is not consent to publish.
-- The one exception is that re-publishing is a separate query too, so this never has to clear it.
--
-- `signature` is written by the caller and MUST cover (vector, provenance, sample_size,
-- computed_at) -- the claim and its sample. computed_at is set by the database so the signature
-- covers a value the caller cannot backdate.
INSERT INTO instance_taste_profile (instance_id, vector, provenance, sample_size, computed_at, signature)
VALUES (
    sqlc.arg(instance_id),
    sqlc.arg(vector)::JSONB,
    sqlc.arg(provenance)::JSONB,
    sqlc.arg(sample_size),
    NOW(),
    sqlc.narg(signature)
)
ON CONFLICT (instance_id) DO UPDATE SET
    vector       = EXCLUDED.vector,
    provenance   = EXCLUDED.provenance,
    sample_size  = EXCLUDED.sample_size,
    computed_at  = EXCLUDED.computed_at,
    signature    = EXCLUDED.signature
RETURNING *;

-- name: PublishTasteProfile :one
-- Make an already-computed profile visible. Opt-in, and only over a SIGNED profile.
--
-- The `signature IS NOT NULL` predicate is not decoration: it means the publish path cannot
-- expose an unsigned profile even if the Go guard is bypassed or a future caller forgets it. The
-- schema has the same rule as a CHECK, and this is the query-level restatement so the failure is
-- "no rows updated" rather than a constraint name.
--
-- computed_at is untouched, so an unchanged profile keeps its original signature validity:
-- re-publishing is a visibility decision and says nothing about whether the numbers are real.
UPDATE instance_taste_profile
SET published_at = NOW()
WHERE instance_id = sqlc.arg(instance_id)
  AND published_at IS NULL
  AND signature IS NOT NULL
RETURNING *;

-- name: UnpublishTasteProfile :one
-- Withdraw a profile from the directory without deleting it. The opt-in has to be reversible --
-- "shared only on opt-in" with no way back is not consent.
--
-- Returns no row when there was nothing published, which the service distinguishes from a
-- database failure by checking the error, not by treating an empty result as success.
UPDATE instance_taste_profile
SET published_at = NULL
WHERE instance_id = sqlc.arg(instance_id)
  AND published_at IS NOT NULL
RETURNING *;

-- name: GetOwnTasteProfile :one
-- This instance's profile, published or not.
--
-- No `published_at` predicate ON PURPOSE: an operator has to be able to see what they computed
-- in order to decide whether to publish it. Refusing to show it would make publishing a blind
-- act. Exposed at ADMIN and used by the resolver for the operator's own row only -- it is keyed
-- by the calling instance, so a client cannot ask for another instance's unpublished profile.
SELECT * FROM instance_taste_profile
WHERE instance_id = sqlc.arg(instance_id);

-- name: ListPublishedTasteProfiles :many
-- Every published profile, for the client-side match.
--
-- The privacy property is WHY this is a list the client downloads and ranks locally: the user's
-- taste fingerprint is never sent to a server to obtain a match, so no endpoint here can accept
-- it. This query returns AGGREGATE profiles only.
--
-- Ordered by instance_id rather than by anything about the instance: ordering here would be a
-- ranking, and §7.25.7 forbids pay-to-rank. The fit computation and the anti-concentration slot
-- are the client's, applied to this unordered set.
SELECT * FROM instance_taste_profile
WHERE published_at IS NOT NULL
ORDER BY instance_id;

-- name: CountPublishedTasteProfiles :one
-- How many instances are in the directory at all.
--
-- Exists because "no instances have published" and "the finder is broken" must be
-- distinguishable, and a client rendering an empty directory from an error response cannot tell
-- them apart any more than a service can.
SELECT COUNT(*) FROM instance_taste_profile
WHERE published_at IS NOT NULL;

-- name: CountInstances :one
-- Total instances known, published or not. The anti-concentration slot needs the DENOMINATOR:
-- "a smaller community that fits" only means something relative to how many exist.
SELECT COUNT(*) FROM instances;

-- name: ListDirectoryInstances :many
-- Instance metadata for the directory listing, joined to the published profile.
--
-- LEFT JOIN, and that is deliberate. An instance with no published profile is still a real
-- instance and belongs in a filter's result set -- someone browsing by language or content policy
-- has not published taste and should still see it, listed with fit UNKNOWN rather than absent.
-- An INNER JOIN would silently hide every instance that declined to opt in, which turns "I chose
-- not to share my taste" into "I do not exist".
--
-- The filter columns come from `instances.capability_profile`, which is JSONB, so they are read
-- with ->> and compared as text. Deliberately loose: capability_profile is a free-form document
-- this fork does not control the shape of, and a filter that required a specific key would
-- exclude every instance whose operator wrote their metadata differently. A missing key yields
-- NULL, and every comparison below treats NULL as "not stated" rather than as a match.
SELECT
    i.id,
    i.name,
    i.fingerprint,
    i.capability_profile,
    -- The instance's PUBLISHED KEYS, selected so a reader can verify the profile's
    -- signature without a second round trip. The whole array, not just the newest key:
    -- 7.17.2 requires rotation to be representable, so a signature made before a rotation
    -- verifies against the key that signed it.
    i.federation_keys,
    -- Provenance is part of the SIGNED claim, not decoration: 7.25.8 calls a profile
    -- "sparse vectors with provenance", so a verifier that cannot read it cannot
    -- reassemble the signed bytes and would report UNKNOWN for every profile.
    p.provenance,
    p.sample_size,
    p.computed_at,
    p.published_at,
    p.signature,
    p.vector
FROM instances i
LEFT JOIN instance_taste_profile p
    ON p.instance_id = i.id AND p.published_at IS NOT NULL
WHERE
    -- Filters are all "NULL-safe matches": a filter the caller did not supply is omitted from
    -- the WHERE entirely, and a filter the caller DID supply matches only an instance that
    -- states it. That is the opposite of a COALESCE-to-default, which would make an unset
    -- filter match every instance that also has it unset and silently widen the result set.
    (sqlc.narg(filter_language)::TEXT IS NULL
        OR i.capability_profile ->> 'language' = sqlc.narg(filter_language)::TEXT)
    AND (sqlc.narg(filter_content_policy)::TEXT IS NULL
        OR i.capability_profile ->> 'content_policy' = sqlc.narg(filter_content_policy)::TEXT)
    AND (sqlc.narg(filter_access_model)::TEXT IS NULL
        OR i.capability_profile ->> 'access_model' = sqlc.narg(filter_access_model)::TEXT)
    AND (sqlc.narg(filter_moderation_style)::TEXT IS NULL
        OR i.capability_profile ->> 'moderation_style' = sqlc.narg(filter_moderation_style)::TEXT)
    AND (sqlc.narg(accepting_members)::BOOLEAN IS NULL
        OR (i.capability_profile ->> 'accepting_members')::BOOLEAN
           = sqlc.narg(accepting_members)::BOOLEAN)
    AND (sqlc.narg(min_uptime)::DOUBLE PRECISION IS NULL
        OR (i.capability_profile ->> 'uptime')::DOUBLE PRECISION
           >= sqlc.narg(min_uptime)::DOUBLE PRECISION)
-- PAGINATION IS NOT OPTIONAL HERE. An unbounded directory listing over `instances` -- a table
-- every instance can add rows to -- is a denial-of-service vector reachable from a READ role.
-- The service also bounds the value (directory.maxPageSize), so a caller cannot ask for the whole
-- table; this LIMIT is the second of the two bounds, not the only one.
-- THE ANTI-CONCENTRATION SLOT (SPEC 7.25.7: "a smaller community that fits, so the largest
-- instance is not automatically first", beside "no pay-to-rank").
--
-- It is a TIE-BREAK on sample_size, NOT a promotion for small instances, and that shape is
-- deliberate on three counts:
--
--   1. IT CANNOT BE PAY-TO-RANK. First place is not for sale, because the slot only decides
--      between instances of EQUAL fit -- it never promotes anyone above a better fit.
--   2. IT CANNOT KEY ON MEMBER COUNT. `users` has NO instance linkage (migration 96 creates
--      `instances`; nothing maps a user to one), so a remote instance's member count is not
--      knowable server-side, and a SELF-REPORTED one is the pay-to-rank vector 7.25.8 forbids:
--      an operator who wanted the slot would simply lie downward. So "smaller community" is
--      read here as "rests on less evidence", which nobody can buy.
--   3. IT MUST NOT REWARD SILENCE. An unpublished profile is all-NULL in the LEFT JOIN, so the
--      default NULLS FIRST would rank a declining instance as the smallest community and put
--      it at the front. NULLS LAST is the entire defence.
--
-- sample_size ASC (smaller evidence base first), then computed_at DESC for freshness, then
-- id for determinism -- an unstable ORDER BY makes OFFSET return a row twice or skip it.
ORDER BY p.sample_size ASC NULLS LAST, p.computed_at DESC NULLS LAST, i.id

LIMIT sqlc.arg(limit_count) OFFSET sqlc.arg(offset_count);

-- name: CountDirectoryInstances :one
-- How many instances match the filters, ignoring pagination. The client needs the total to show
-- "showing 20 of 340", and computing it from the page would make a full page look like everything.
--
-- The identical WHERE is repeated rather than factored into a view: a view would be one more
-- object to keep in step with the query above, and a filter list that drifts between "the page"
-- and "the total" is a bug that reads as a pagination problem.
SELECT COUNT(*)
FROM instances i
WHERE
    (sqlc.narg(filter_language)::TEXT IS NULL
        OR i.capability_profile ->> 'language' = sqlc.narg(filter_language)::TEXT)
    AND (sqlc.narg(filter_content_policy)::TEXT IS NULL
        OR i.capability_profile ->> 'content_policy' = sqlc.narg(filter_content_policy)::TEXT)
    AND (sqlc.narg(filter_access_model)::TEXT IS NULL
        OR i.capability_profile ->> 'access_model' = sqlc.narg(filter_access_model)::TEXT)
    AND (sqlc.narg(filter_moderation_style)::TEXT IS NULL
        OR i.capability_profile ->> 'moderation_style' = sqlc.narg(filter_moderation_style)::TEXT)
    AND (sqlc.narg(accepting_members)::BOOLEAN IS NULL
        OR (i.capability_profile ->> 'accepting_members')::BOOLEAN
           = sqlc.narg(accepting_members)::BOOLEAN)
    AND (sqlc.narg(min_uptime)::DOUBLE PRECISION IS NULL
        OR (i.capability_profile ->> 'uptime')::DOUBLE PRECISION
           >= sqlc.narg(min_uptime)::DOUBLE PRECISION);