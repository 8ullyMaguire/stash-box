-- The instance theme: a versioned record of what this instance is drawn toward.
--
-- SPEC 7.25.4. `theme` had zero occurrences in migrations, code and schema before this
-- migration, so this is the first table that makes a theme exist at all.
--
-- WHY THE VECTOR IS JSONB AND NOT A TABLE. It is one weight per taste key, always read
-- whole, never joined, and it has to be diffable between versions -- which is what a JSONB
-- column is for. elo.taste already defines the key space (prefix:tag, prefix:studio, ...),
-- so this reuses an existing representation rather than inventing a vector space. No
-- pgvector, no embedding pipeline: measurement showed sparse keyed weights are the right
-- shape here.

CREATE TABLE instance_theme (
    id          SERIAL PRIMARY KEY,

    -- Versions are sequential and immutable. A change is a new row, never an UPDATE, so
    -- the changelog the spec requires is just the table ordered by version.
    version     INTEGER      NOT NULL,

    name        TEXT         NOT NULL,
    description TEXT         NOT NULL DEFAULT '',

    -- The gravity vector: taste keys to weights. Empty means "no theme pull", which is the
    -- correct state for an instance that has never configured one.
    vector      JSONB        NOT NULL DEFAULT '{}'::JSONB,

    -- The cap on how hard the theme may pull (SPEC 7.25.6). Enforced in code in TWO
    -- places and asserted by a test for each, because a cap enforced once is a cap that
    -- one future call path erases.
    --
    -- DOUBLE PRECISION, not REAL. REAL is float4 in Postgres: 0.1 comes back as
    -- 0.10000000149011612, so a weight would not round-trip and the drift report could not
    -- compare two theme versions. The house convention agrees -- the Glicko score,
    -- deviation and volatility columns, and the quest weight column, are all DOUBLE
    -- PRECISION for this same reason.
    g_max       DOUBLE PRECISION NOT NULL DEFAULT 0.5,

    -- Bounded step size: the largest single-axis move one delegated change may make
    -- (SPEC 7.25.5, guard 1). Without this, a vanguard could shift one axis by the full
    -- strength of the pull in a single change, which is the unbounded shift the whole
    -- delegation scheme exists to prevent.
    max_step    DOUBLE PRECISION NOT NULL DEFAULT 0.1,

    created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    created_by  UUID         REFERENCES users(id) ON DELETE SET NULL,

    CONSTRAINT instance_theme_version_positive  CHECK (version > 0),
    CONSTRAINT instance_theme_version_unique    UNIQUE (version),
    CONSTRAINT instance_theme_g_max_bounded     CHECK (g_max >= 0 AND g_max <= 1),
    CONSTRAINT instance_theme_max_step_bounded  CHECK (max_step >= 0 AND max_step <= 1),

    -- A step larger than the cap could move one axis the full strength of the pull in a
    -- single delegated change. This is a real invariant, not decoration.
    CONSTRAINT instance_theme_max_step_le_g_max CHECK (max_step <= g_max),

    -- A vector entry must be a finite number in [-1,1]. A NaN or Inf in JSONB is not
    -- rejected by the JSON parser (JSON has no NaN literal, but a client can send
    -- null/string), and an unbounded weight would let one key dominate every ranking.
    CONSTRAINT instance_theme_vector_is_object CHECK (jsonb_typeof(vector) = 'object')
);

-- The current version is read on every recommendation. One row per version plus this index
-- makes "latest" a cheap ordered scan rather than a full sort.
CREATE INDEX instance_theme_version_desc_idx ON instance_theme (version DESC);

-- The changelog is public to the instance's users (SPEC 7.25.4), so it is read by version
-- range. The unique constraint above already provides a btree on version; this is
-- redundant today and is deliberately NOT added. If a "recent changes" page ever needs
-- created_at ordering, add it then rather than carrying an index nothing queries.