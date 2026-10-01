-- Per-(entity, field) verified-unknown state. Phase 3a (SPEC §7.24.1).
--
-- §7.24.1 in full:
--
--	"Nothing in 95 migrations can express 'this field is confirmed-absent', so
--	completion can never legitimately reach 100%, gaps that are unanswerable get
--	bountied forever, and quests recycle."
--
-- A row here is an ASSERTION: somebody said "this field does not exist in the world,
-- and here is why I know". Absence of a row is the absence of an assertion -- NOT an
-- assertion of absence.
--
-- THE NULLABLE DESIGN IS THE POINT, and it is the first thing a future migration
-- will be tempted to "fix":
--
--	If reason_code were NOT NULL, migrating an existing database would have to invent
--	an assertion for every (entity, field) pair, and every invented "unknown" would be
--	a fact nobody verified. Completion would jump to 100% across the whole instance on
--	the day the migration ran, which is the exact failure §7.24.1 was adopted to fix.
--	Adding the NOT NULL is not a schema tidy-up; it is a fabricated fact at scale.
--
-- The polymorphic (entity_type, entity_id) shape follows 76_add_user_trust and
-- 77_add_elo_ratings rather than four FK columns, for the reason 77 gives in its
-- comment: a column per entity type means every new entity type needs a migration.

CREATE TABLE "field_verification_state" (
    "id" UUID PRIMARY KEY,
    "entity_type" VARCHAR(32) NOT NULL,
    "entity_id" UUID NOT NULL,
    -- The qualified field name, e.g. "performer.birthdate" or "scene.date".
    -- A dotted path rather than a bare column name because "date" means different
    -- things on a scene and a performer, and a bare name would collide across types.
    "field" VARCHAR(64) NOT NULL,

    -- §7.24.1: "It carries a reason code, not free text. 'Birthdate is not publicly
    -- knowable' and 'birthdate exists but nobody has looked' are different facts, and
    -- the second must stay farmable. A free-text reason collapses them."
    --
    -- Two codes, and the pair is load-bearing in both directions:
    --   not_publicly_knowable -- the fact does not exist to be found. Suppresses the
    --                           gap: a scene with no publicly-known studio should not
    --                           sit at 80% forever.
    --   not_yet_looked        -- nobody has checked. Does NOT suppress the gap, and
    --                           stays farmable: this is the honest "still open" state.
    -- Making these interchangeable is the bug Gate 2 exists to catch.
    "reason_code" VARCHAR(32) NOT NULL,

    -- Who asserted it. NOT NULL: an assertion with no author is unverifiable and
    -- unappealable. uploader_id rather than a direct users FK is the convention the
    -- existing edit machinery already uses for credentialed actors.
    "asserted_by" UUID NOT NULL,
    "asserted_at" TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),

    -- Optional provenance. Nullable because "I looked and there is nothing" is a
    -- legitimate assertion with no source -- requiring one would push people to
    -- invent a URL, which is the fabrication §7.24.1 is trying to prevent.
    "source_id" UUID,

    CONSTRAINT "field_verification_state_reason_known"
        CHECK ("reason_code" IN ('not_publicly_knowable', 'not_yet_looked')),
    CONSTRAINT "field_verification_state_entity_type_known"
        CHECK ("entity_type" IN ('performer', 'scene', 'studio', 'tag')),
    -- chr(), not char(): `char` is a TYPE name, not a function, so `char(9)` is a
    -- syntax error rather than a tab. Measured, not assumed -- and the error points
    -- at the `||`, so it reads like an operator problem rather than a typo.
    --
    -- The explicit character set matters: trim(x) with one argument strips SPACES
    -- ONLY, so a field consisting of a single tab would pass a length(trim(x)) > 0
    -- check while being blank. This is the same hole migrations 99 and 101 have.
    CONSTRAINT "field_verification_state_field_not_blank"
        CHECK (length(trim("field", ' ' || chr(9) || chr(10) || chr(13))) > 0)
);

-- One live assertion per (entity, field).
--
-- NULLS NOT DISTINCT is not needed here -- every column in the key is NOT NULL -- but
-- the equivalent guard IS needed against a second assertion silently coexisting,
-- because two rows for one field mean completion reads whichever the query returns
-- first, and which one that is depends on the plan.
CREATE UNIQUE INDEX "index_field_verification_state_entity_field"
    ON "field_verification_state" ("entity_type", "entity_id", "field");

-- Deliberately NOT indexed on asserted_by: nothing in §7.24.1 reads "everything this
-- user asserted", and an index nobody queries is write amplification. The unique index
-- above already serves the access pattern that exists -- "is this field asserted
-- unknown?" for one entity -- since its leading columns are entity_type, entity_id.

-- An assertion is REVOKABLE, and revocation must not erase the record that it was
-- made. §7.24.1 makes this an edit, so it arrives through the consensus machinery and
-- can be voted down -- which means "the assertion exists" and "the assertion currently
-- stands" are different questions, and collapsing them into one nullable field would
-- lose the history the edit trail exists to keep.
CREATE TABLE "field_verification_revocation" (
    "id" UUID PRIMARY KEY,
    "verification_id" UUID NOT NULL,
    "revoked_by" UUID NOT NULL,
    "revoked_at" TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    FOREIGN KEY ("verification_id")
        REFERENCES "field_verification_state" ("id") ON DELETE CASCADE
);

-- At most one revocation per assertion. Without this, a second revoke is either an
-- error or a silent overwrite depending on which query runs, and the edit trail
-- becomes non-deterministic.
CREATE UNIQUE INDEX "index_field_verification_revocation_verification"
    ON "field_verification_revocation" ("verification_id");