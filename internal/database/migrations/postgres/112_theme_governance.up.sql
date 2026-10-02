-- SPEC 7.25.5: durable state for the theme's governance half.
--
-- Migration 111 created instance_theme, the versioned RECORD of what the theme is. It does
-- not store how the theme gets changed, which is the half with the guards: who may propose,
-- who may veto, when a delegation expires, and what happened. This migration adds that.
--
-- Without it, theme.Service holds proposals, delegations and the audit trail in process
-- memory. A restart silently discards them, which breaks SPEC 7.25.5 guard 7 ("proposals,
-- applications and vetoes are all logged") in the one way that matters: the rows that vanish
-- are precisely the ones nobody was watching.

-- Proposals: a pending or completed change to the theme.
--
-- Diff is JSONB rather than a child table. The keys are taste keys, the set is open, and the
-- guards (SPEC 7.25.5) reason about the DELTA per axis rather than about a fixed schema. A
-- normalised table would put the key vocabulary in the schema, where adding one would be a
-- migration, and the vocabulary belongs to elo.taste.
--
-- applied_at is nullable and read by the rate limit (guard 2). NULL means "never applied",
-- which is distinguishable from the zero time and from an application at the epoch.
CREATE TABLE instance_theme_proposal (
    id          BIGSERIAL PRIMARY KEY,
    version     INTEGER          NOT NULL,
    name        TEXT             NOT NULL,
    diff        JSONB            NOT NULL DEFAULT '{}'::JSONB,
    proposer    UUID             NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at  TIMESTAMPTZ      NOT NULL DEFAULT NOW(),
    vetoed      BOOLEAN          NOT NULL DEFAULT FALSE,
    veto_reason TEXT             NOT NULL DEFAULT '',
    applied     BOOLEAN          NOT NULL DEFAULT FALSE,
    applied_at  TIMESTAMPTZ
);

-- The rate limit counts applications per proposer inside a window, so that is the access
-- path. Partial, because the guard only ever reads applied rows and the table will
-- accumulate far more proposed-but-never-applied ones.
CREATE INDEX instance_theme_proposal_rate_idx
    ON instance_theme_proposal (proposer, applied_at DESC)
    WHERE applied;

-- Open proposals, for the admin's veto queue. Same reasoning: the admin reads unapplied rows.
CREATE INDEX instance_theme_proposal_open_idx
    ON instance_theme_proposal (created_at DESC)
    WHERE NOT applied AND NOT vetoed;

-- Delegations: who currently holds the right to propose. Guard 4's seat cap and term.
--
-- user_id is the primary key rather than a surrogate, so the seat cap can be counted with a
-- plain COUNT(*) and a renewal is an UPSERT rather than an insert-then-find-the-duplicate.
CREATE TABLE instance_theme_delegation (
    user_id      UUID        PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    granted_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    term_ends_at TIMESTAMPTZ NOT NULL,
    granted_by   UUID        REFERENCES users(id) ON DELETE SET NULL
);

-- Audit: the trail SPEC 7.25.5 guard 7 requires, in mod_audit's shape so there is one trail
-- format across the instance.
--
-- action is TEXT with a CHECK rather than a Postgres ENUM, deliberately. AuditAction is a Go
-- const set that this repo extends by deploy, and a Go const and a Postgres ENUM cannot be
-- extended together. The CHECK keeps the vocabulary closed without making a deploy a
-- migration. The Go side asserts parity with this list in theme_test.go, which is the check
-- that would catch the two drifting.
CREATE TABLE instance_theme_audit (
    id        BIGSERIAL PRIMARY KEY,
    action    TEXT        NOT NULL,
    user_id   UUID        REFERENCES users(id) ON DELETE SET NULL,
    target_id BIGINT,
    data      JSONB       NOT NULL DEFAULT '{}'::JSONB,
    reason    TEXT        NOT NULL DEFAULT '',
    at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT instance_theme_audit_action_check CHECK (
        action IN (
            'THEME_PROPOSED',
            'THEME_APPLIED',
            'THEME_VETOED',
            'THEME_DELEGATED',
            'THEME_UNDELEGATED'
        )
    )
);

-- The admin's audit view and the export in SPEC 7.26 phase E both read newest-first.
CREATE INDEX instance_theme_audit_recent_idx ON instance_theme_audit (at DESC);

-- UNIQUE on instance_theme.version, which 112's CreateThemeVersion depends on.
--
-- Without it two admins applying changes concurrently can both compute max(version)+1 and both
-- insert, leaving two rows claiming to be the live theme -- and every query that resolves "the
-- theme in force" by taking the highest version then has no single answer. The ordering index
-- migration 111 created is on version DESC but is not unique, so it does not prevent this.
--
-- This ALTER rather than a new migration: 112 is not applied anywhere yet (it landed minutes
-- ago in this same change set), so amending it keeps the history clean. Once an instance has
-- run 112, a corrective migration would be required -- which is why the constraint belongs here
-- rather than in a follow-up that could be forgotten.
ALTER TABLE instance_theme
    ADD CONSTRAINT instance_theme_version_unique UNIQUE (version);

-- A user's own gravity slider (SPEC 7.25.6): 0 = pure personal, 1 = pure instance theme.
--
-- Separate from the theme's g_max on purpose. g_max is the INSTANCE's ceiling on its own
-- taste and belongs to an operator; this is the USER's preference within it, and conflating
-- them would let any user's preference move the instance ceiling.
--
-- gravity is DOUBLE PRECISION, not REAL. REAL is float4, so 0.1 stores as
-- 0.10000000149011612 and a slider read back disagrees with the slider written. This is the
-- same trap as instance_theme.vector's weights, and the same fix.
CREATE TABLE user_gravity_preference (
    user_id UUID        PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    gravity DOUBLE PRECISION NOT NULL DEFAULT 0.25,
    -- Constrained in the database as well as in Go. The Go side clamps via
    -- config.ClampThemeShare; a CHECK makes the invariant hold for a row written by psql, a
    -- bulk load, or a future migration that forgets the accessor.
    CONSTRAINT user_gravity_preference_range_check CHECK (gravity >= 0 AND gravity <= 1)
);

-- Why the slider default lives in a column DEFAULT and not only in config.GetThemeDefault:
-- config supplies the value for a user who has never set one, and this supplies the value
-- for a row that exists for another reason. Both paths agree at 0.25 (SPEC 7.25.6), and
-- user_gravity_preference_test asserts the two agree rather than trusting the comment.
ALTER TABLE user_gravity_preference
    ALTER COLUMN gravity SET DEFAULT 0.25;
