-- 114: the published taste profile -- SPEC §7.25.7, §7.25.8.
--
-- Why this table and not a reuse of `instance_taste_vectors` (migration 96):
--
-- `instance_taste_vectors` exists, is well-constrained, and has **zero readers and zero
-- writers** -- no sqlc query and no Go code touches it. It also stores a DENSE fixed-dimension
-- array (`jsonb_array_length(vector) = dimensions`), while §7.25.8 is explicit that taste
-- fingerprints are SPARSE vectors with provenance:
--
--     Taste fingerprints are sparse vectors with provenance, computed locally and shared
--     only on opt-in, pseudonymous by default.
--
-- Dense-vs-sparse is not a preference here. A dense profile must decide a dimensionality up
-- front and pad every absent key with a zero, so publishing one leaks the key space's size and
-- makes every profile the same shape to compare. A sparse profile is a map from taste key to
-- weight; two profiles are comparable without either having declared a dimensionality. `elo.taste`
-- already defines the key space, and migration 111 stores a theme vector in exactly this shape,
-- so this reuses a representation the repo already has rather than inventing a third.
--
-- So `instance_taste_vectors` is left alone (it is applied and immutable) and this adds what
-- the spec actually asks for. If a dense vector is genuinely wanted later, it belongs as a
-- projection of this table, not as a second source of truth.

CREATE TABLE instance_taste_profile (
    instance_id     UUID        PRIMARY KEY
                                   REFERENCES instances (id) ON DELETE CASCADE,

    -- SPARSE: taste key -> weight. 'tag:hdr', 'studio:mgw', and so on, using the SAME key space
    -- as elo.TasteVectorFor and instance_theme.vector, so a profile, a theme and a user's own
    -- taste vector are directly comparable with no translation table.
    --
    -- Empty is a legal and meaningful state: an instance with no votes has no population taste
    -- to publish. It is NOT the same as "no profile published" -- that is `published_at`.
    vector          JSONB       NOT NULL DEFAULT '{}'::JSONB,

    -- The number of SAMPLE VOTES the vector was computed from. Load-bearing, not decorative: a
    -- taste profile derived from four votes is an opinion, not a population statistic, and §7.25.7
    -- requires uncertainty to be STATED rather than hidden. A client needs this number to decide
    -- whether to show a confidence band, so it is stored rather than recomputed per reader.
    sample_size     INTEGER     NOT NULL DEFAULT 0
                                   CONSTRAINT instance_taste_profile_sample_size_nonnegative
                                       CHECK (sample_size >= 0),

    -- WHICH keys contributed. A profile over 40 keys sampled from 4 votes is over-fitted and a
    -- reader cannot see that from sample_size alone, because a large key count with a large
    -- sample is a different claim from the same key count with a small one.
    --
    -- JSONB and not a derived count, because provenance is what §7.25.8 asks for and a bare
    -- integer cannot say WHICH keys.
    provenance      JSONB       NOT NULL DEFAULT '{}'::JSONB,

    -- WHEN the vector was computed over the votes. Distinct from published_at: a profile can be
    -- computed and held back, and a vector's AGE is the honest bound on how much it can be
    -- trusted -- votes keep arriving, so a stale profile is a claim about a past population.
    computed_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- WHEN it became visible. NULL means "computed but not published", which is the opt-in
    -- default §7.25.8 requires: an instance publishes nothing until it chooses to.
    published_at    TIMESTAMPTZ,

    -- THE SIGNATURE. §7.25.7: "Profiles are signed and computed, not self-described -- an
    -- instance cannot claim a taste its data does not show."
    --
    -- Over (vector, provenance, sample_size, computed_at): the claim itself plus the sample that
    -- produced it. NOT over published_at, so re-publishing an unchanged profile does not
    -- invalidate its signature -- visibility is the local operator's decision and says nothing
    -- about whether the numbers are real.
    signature       TEXT,

    -- An unsigned profile is not publishable. Enforced in the schema because the publish path is
    -- the ONLY thing standing between a self-described profile and a finder that ranks by
    -- marketing, and a Go-only guard is bypassed by any non-Go writer.
    CONSTRAINT instance_taste_profile_published_must_be_signed
        CHECK (published_at IS NULL OR signature IS NOT NULL)
);

-- A profile's age is read by every reader deciding how much to trust it, and the finder sorts
-- on it. Partial on published profiles, because an unpublished row has no age to be stale
-- about.
CREATE INDEX instance_taste_profile_published_at_idx
    ON instance_taste_profile (published_at DESC)
    WHERE published_at IS NOT NULL;

-- WHITESPACE IS NOT A SIGNATURE. Measured on this server (Postgres 18.6):
--
--   select length(trim('   '))  -- 0    -> spaces ARE stripped
--   select length(trim(E'\t'))  -- 1    -> a TAB IS NOT
--
-- `trim()` in Postgres strips SPACES only, not whitespace generally, so a plain
-- `length(signature) > 0` accepts a tab-only signature -- the shape a hand-edited row or a
-- truncated write gets, and one that verifies as a "signature" while carrying no evidence.
--
-- `btrim(x, class) = ''` IS "blank", so the test is `<> ''`; no length clause is needed, and
-- adding one as a third OR branch makes the whole constraint a tautology (every string is
-- either non-empty or blank), which refuses nothing. The class is spelled out rather than
-- bare `trim` for the reason above.
--
-- Named because a test asserts on the name: Postgres auto-names unnamed table CHECKs
-- POSITIONALLY, and the position moves when a constraint is inserted above it, so an assertion
-- on an unnamed one silently tests a different constraint after any edit.
ALTER TABLE instance_taste_profile
    ADD CONSTRAINT instance_taste_profile_signature_not_empty
        CHECK (signature IS NULL OR btrim(signature, E' \t\n\r\f\v') <> '');

-- The vector must be an OBJECT, not an array or a scalar. An array here is the dense shape this
-- table exists to replace, and it would pass a bare jsonb_typeof = 'object' check only if that
-- check is written -- so it is written.
ALTER TABLE instance_taste_profile
    ADD CONSTRAINT instance_taste_profile_vector_is_object
        CHECK (jsonb_typeof(vector) = 'object');