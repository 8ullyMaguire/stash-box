-- Storage allocation and the allocation log. Phase 4 Step 6 (SPEC §7.18.3).
--
-- THE INVERSION, in §7.18.3's own words:
--
--   "scored by: instance taste vector, vanguard taste vectors (weighted
--    highest), high-trust user vectors (medium), general user vector (low),
--    peer demand signals, preservation urgency (rare content, endangered
--    replicas), and curation completion score -- MORE COMPLETE METADATA IS
--    PREFERRED, because an archived scene nobody can search for has been
--    preserved in the least useful sense."
--
-- So enjoyment does not win. Among content that is EQUALLY enjoyable, the more
-- completely curated one is placed, and the score_breakdown below records the
-- components so an operator can see which one decided it. A single opaque score
-- would be untunable, and §7.18.3's reason for keeping a log at all is tuning.
CREATE TABLE "storage_allocations" (
    "id" UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    "instance_id" UUID NOT NULL
        REFERENCES "instances" ("id") ON DELETE CASCADE,
    "scene_id" UUID NOT NULL
        REFERENCES "scenes" ("id") ON DELETE CASCADE,

    -- The total, as a float rather than an integer. The components are fractional
    -- (a taste-vector cosine, a weighted mean of user vectors), and rounding the
    -- total to an integer would make two placements with genuinely different
    -- breakdowns compare equal -- which is the untunable case §7.18.3's log
    -- exists to prevent.
    -- NaN is the value this has to exclude, and Postgres's own semantics are
    -- what make that non-obvious. MEASURED on this server, not assumed:
    --
    --   SELECT ('NaN'::float8 = 'NaN'::float8);        -- true
    --   SELECT ('NaN'::float8 > 'Infinity'::float8);   -- true
    --
    -- So the obvious `"score" = "score"` self-comparison ACCEPTS NaN (Postgres
    -- orders NaN equal to itself and above every other float, following IEEE
    -- 754's compareNaNs), and a `<> 'Infinity'` bound accepts it too. A CHECK
    -- written either way admits the one value that cannot be ranked: a NaN score
    -- compares false against everything in Go, so the allocation ordering would
    -- silently stop being a total order with no error reported anywhere.
    --
    -- The working test is the RANGE: NaN is above +Infinity, so an upper bound of
    -- 'Infinity'::float8 excludes it, and a finite score is necessarily below
    -- that. isfinite() is not available for double precision in Postgres (it
    -- exists for numeric and for dates), so the bound is the idiom.
    "score" DOUBLE PRECISION NOT NULL
        CONSTRAINT "storage_allocations_score_finite"
            CHECK ("score" < 'Infinity'::float8 AND "score" > '-Infinity'::float8),

    -- The components, keyed by name: instance_taste, vanguard, high_trust,
    -- general_user, peer_demand, preservation_urgency, completion. An OBJECT,
    -- checked, because a bare number would be a score nobody can tune.
    --
    -- Stored rather than recomputed on read for the same reason metadata_changes
    -- stores its state: an operator asking "why was this placed" six months later
    -- needs the numbers as they were THEN. The taste vectors that produced them
    -- will have moved.
    "score_breakdown" JSONB NOT NULL
        CONSTRAINT "storage_allocations_breakdown_is_object"
            CHECK (jsonb_typeof("score_breakdown") = 'object'),

    -- WHY, in the operator's words. NOT NULL and non-empty: §7.18.3 makes the log
    -- the audit surface ("so operators can audit and tune what was placed and
    -- why"), and "why" is the half that a breakdown cannot supply -- a breakdown
    -- says what the numbers were, a reason says what was being optimised for.
    "reason" TEXT NOT NULL
        CONSTRAINT "storage_allocations_reason_not_empty"
            CHECK (length("reason") > 0),

    "allocated_at" TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- One placement per (instance, scene). UNIQUE, and the scheduler's upsert
    -- target: a retry of the same write updates the row instead of adding a
    -- second one describing the same placement, which would make both the
    -- allocation count and the "is this scene already here" check wrong.
    --
    -- This is one of the few UNIQUE constraints in the phase that is NOT a
    -- partial index, and deliberately so -- unlike attestations and alerts, there
    -- is no history requirement here: a placement is a current fact, not an
    -- event stream, and the audit value is in the score_breakdown and reason
    -- (which the upsert overwrites, because they describe the placement as
    -- recorded rather than what the scheduler once believed).
    CONSTRAINT "storage_allocations_instance_scene_unique"
        UNIQUE ("instance_id", "scene_id")
);

-- The audit read, and the one an operator actually makes: "what has this instance
-- placed, newest first". Without this index a large log is a sequential scan of
-- every placement ever made.
CREATE INDEX "storage_allocations_instance_idx"
    ON "storage_allocations" ("instance_id", "allocated_at" DESC);

-- The scheduling read: "which unplaced scenes would score highest". The score
-- column is indexed DESC because the ranking IS the score -- a B-tree on the
-- score is the ranking, and computing it in SQL and sorting in the application
-- would move the tie-breaking rule out of the database where it belongs.
CREATE INDEX "storage_allocations_score_idx"
    ON "storage_allocations" ("score" DESC);

-- ALLOCATION PREFERENCES. §7.18.3: "Users may submit allocation preferences,
-- which enter the scoring as an INPUT RATHER THAN AN OVERRIDE."
--
-- That is the whole reason this is a table of SIGNALS rather than a column that
-- forces the placement: a preference that could override would let a user place
-- anything anywhere, and the mesh's storage would become a spam surface. As a
-- signal, a preference tilts the score and the other inputs still decide.
CREATE TABLE "allocation_preferences" (
    "id" UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    -- The user expressing the preference. A local user id: a preference is a
    -- request about this instance's own allocation, and a remote user's id would
    -- have to be a shadow row the receiver never authenticated (the same
    -- reasoning reputation_attestations.subject_user_id gives for NOT having a FK).
    "user_id" UUID NOT NULL
        REFERENCES "users" ("id") ON DELETE CASCADE,

    "instance_id" UUID NOT NULL
        REFERENCES "instances" ("id") ON DELETE CASCADE,

    -- What the user wants more or less of, as a weight per signal. Bounded to
    -- [-1, 1] on both sides: unbounded weights would let one user outrank every
    -- taste vector in the mesh, which is the override §7.18.3 forbids arriving
    -- through.
    -- Bounded per signal to [-1, 1] by the service (see the Go check), and NOT
    -- by a CHECK here: a per-key bound inside a JSONB document is not expressible
    -- as a table CHECK without listing every key, and a CHECK that enumerated the
    -- known signals would silently reject a NEW signal -- which is the wrong
    -- failure for a scoring system whose inputs are still growing. The service
    -- check covers every key it is given, present or future.
    "signal_weights" JSONB NOT NULL
        CONSTRAINT "allocation_preferences_weights_is_object"
            CHECK (jsonb_typeof("signal_weights") = 'object'),

    "updated_at" TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- One preference set per (user, instance). An upsert target, so a user
    -- revising their weights replaces them rather than accumulating rows whose
    -- sum would grow with every edit.
    CONSTRAINT "allocation_preferences_user_instance_unique"
        UNIQUE ("user_id", "instance_id")
);
