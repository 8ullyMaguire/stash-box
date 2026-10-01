-- The unmatched-fingerprint demand table, and the index that serves its refresh.
-- Phase 3a (SPEC §7.24.5). Read by internal/service/fingerprint/demand.go.
--
-- §7.24.5 in full:
--
--	"**The boundary, now load-bearing:** aggregate by **hash and count only** -- never
--	 store or expose the path, the user, or the scene. A miss is evidence that a copy
--	 exists somewhere; the miss record must not become a pointer to it. This is §7A's
--	 rule applied to a table that would otherwise be a quiet cross-instance locator.
--
--	 **Holder count is a lower bound, never a count.** Distinct fingerprint submitters
--	 bounds replicas from below, because one user holding three copies contributes the
--	 same as one holding one. It is exposed **thresholded**, and the endangered-copy
--	 notice (7.24.11, deferred) is built on it."
--
-- A TABLE, NOT A VIEW, and the tooling forced it after four measured attempts. A view is
-- the obvious choice -- it is always current, so a matched copy removes its own demand with
-- no refresh to forget -- and it cannot be built here:
--
--	1. CREATE VIEW in this migration, JOINing `fingerprints`:  sqlc fails,
--	   "relation fingerprints does not exist".
--	2. The same view without the JOIN:  sqlc fails,
--	   "column reference fingerprint_id not found".
--	3. A view over the PRE-34 columns (hash, algorithm):  sqlc ACCEPTS it, and it then
--	   FAILS AT RUNTIME -- "column sf.hash does not exist" -- because 34_fingerprints has
--	   already moved those columns into `fingerprints` by the time 108 executes.
--	4. The view moved to internal/database/views/, which sqlc ignores:  rejected, because
--	   internal/database/database.go embeds ONLY migrations/postgres/*.sql, so a view
--	   anywhere else never reaches a real database at all.
--
-- The cause is that sqlc and golang-migrate DISAGREE about migration order. sqlc parses
-- LEXICALLY by filename; golang-migrate RUNS numerically. Every table a two-digit migration
-- created or reshaped is therefore modelled by sqlc in its pre-34 shape at the point a
-- three-digit file is read -- no fingerprint_id, no `fingerprints`. sqlc cannot model a
-- view whose body needs the post-34 shape, and a view written to the pre-34 shape is wrong
-- at runtime. There is no view that satisfies both, and a migration that passes the linter
-- and dies on the second boot is worse than one that is not written.
--
-- A table sidesteps the whole thing: sqlc parses CREATE TABLE against the post-34 model
-- without evaluating a body, which is why attempt 5 succeeded where 1-4 did not. 107 exists
-- as a documented no-op recording this, so the next person does not spend the cycle again.
--
-- THE BOUNDARY IS NOW STRONGER, not weaker, and that is the real argument for the table.
-- §7.24.5's rule is that no locator may be stored or exposed. A view's shape is whatever
-- its SELECT says, so adding a column means editing a query; this table has FIVE columns and
-- no others, so a locator has nowhere to go. A future change that wanted scene_id or a path
-- would be a migration that adds a column to the table the whole feature is a restriction
-- on -- which is a louder and more reviewable event than a one-line edit to a view body.
--
-- REFRESHED, not computed per read, and the refresh is the cost of the table. The service
-- refreshes it on the same schedule as the popularity views
-- (internal/service/scene/service.go:43 uses REFRESH ... CONCURRENTLY), so the demand
-- board is current to the last refresh rather than to the last request. A demand that is a
-- few minutes stale is the right trade for a read that must never expose a locator, and the
-- staleness is bounded and visible rather than silent.

CREATE TABLE "fingerprint_demand" (
    "fingerprint_id" INTEGER PRIMARY KEY,

    "algorithm" VARCHAR(20) NOT NULL,
    "hash" VARCHAR(255) NOT NULL,

    -- A LOWER BOUND on independent holders, NOT a count of copies: one user holding three
    -- copies is ONE holder. The column is the documentation. Counting submissions would let
    -- a single prolific submitter manufacture the appearance of a widely-held copy, which is
    -- the exact misreading 7.24.5 forbids.
    "holders" BIGINT NOT NULL,

    -- How many of THIS instance's scenes carry the fingerprint. A property of the local
    -- archive, so it discloses nothing about anyone else's copy -- and it is what lets a
    -- submitter see "we have this on 3 scenes, N other people have it too".
    "scenes" BIGINT NOT NULL,

    -- Both counts are at least 1 by construction (a row exists because a submission
    -- exists), so a CHECK here documents the invariant rather than enforcing a new one.
    CONSTRAINT "fingerprint_demand_holders_positive" CHECK ("holders" >= 1),
    CONSTRAINT "fingerprint_demand_scenes_positive" CHECK ("scenes" >= 1)
);

COMMENT ON TABLE "fingerprint_demand" IS
    'Per-fingerprint demand. holders is a LOWER BOUND on replicas (distinct submitters, '
    'not distinct copies). Carries no user, scene or path BY SCHEMA -- the column list is '
    'the boundary (SPEC §7.24.5). Refreshed, not computed per read.';

-- Serves the REFRESH aggregate, which groups by fingerprint_id and counts distinct
-- user_id. Leading column is fingerprint_id for the same reason the GROUP BY leads with it.
--
-- This index was the migration's other half in the view design and survives it: the
-- refresh reads scene_fingerprints, and without it the refresh is a sequential scan of
-- every submission on every refresh.
CREATE INDEX "index_scene_fingerprints_fingerprint_user"
    ON "scene_fingerprints" ("fingerprint_id", "user_id");
