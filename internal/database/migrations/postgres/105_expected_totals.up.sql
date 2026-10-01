-- Per-(entity type) expected-total denominators. Phase 3a (SPEC §7.24.2).
--
-- §7.24.2 in full:
--
--	"§7.7 computes a completion score from missing metadata; a score without a
--	denominator is a ratio with no meaning, and 'the studio's site lists 412 scenes'
--	is the only thing that turns 'catalog the studio' into a countable target.
--
--	 Sourced, trusted-contributor-or-moderator only. A denominator is a claim about
--	 the world, so it carries source_id. An unsourced total is a rumour that silently
--	 deflates every completion score on the instance — worse than having no total,
--	 because the damage is invisible."
--
-- WHAT THIS TABLE IS NOT, and the confusion is the whole design:
--
-- This is NOT the number of scenes that exist. It is the number SOMEONE CLAIMS exists.
-- The difference is the entire reason this table needs provenance: a denominator is the
-- one number every completion score on the instance divides by, so a wrong one does not
-- make ONE entity's score wrong — it makes every entity of that type slightly wrong, in
-- a direction nobody can see, forever.
--
-- THE source_id NOT NULL RULE IS NON-NEGOTIABLE, and this is the migration that
-- enforces it in the schema rather than in a service a future code path can forget:
--
--	An unsourced total is a rumour that silently deflates every completion score.
--
-- Nullable source_id would make that the path of least resistance: a caller with no
-- provenance in hand omits the column, the total lands, and every score built on it is
-- wrong by a factor nobody can audit. There is no legitimate version of "I claim this
-- studio has 400 scenes and I have no idea why" — so the schema refuses it and the
-- refusal is a constraint violation naming the column, not a service error string.
--
-- The polymorphic (entity_type, entity_id) shape follows 76_add_user_trust and
-- 77_add_elo_ratings rather than four FK columns, for the reason 77 gives in its
-- comment: a column per entity type means every new entity type needs a migration.
--
-- LOWER-CASE entity_type, following 77_add_elo_ratings and 103_field_verification_state.
-- The uppercase spelling is `edits.target_type`'s (TargetTypeEnum's vocabulary), and a
-- polymorphic column that spells its keys two ways is one where an equality check and
-- COUNT(DISTINCT ...) disagree about whether two rows are the same entity.

CREATE TABLE "expected_totals" (
    "id" UUID PRIMARY KEY,

    "entity_type" VARCHAR(32) NOT NULL,
    "entity_id" UUID NOT NULL,

    -- How many of this type the claim says exist. CHECK > 0 rather than >= 0: a total
    -- of zero is not a claim about the world, it is the absence of a claim wearing a
    -- number, and "this studio has no scenes" is expressed by DELETING the row, which
    -- returns the score to its denominator-free state rather than pinning it to 0%.
    "total" INTEGER NOT NULL,

    -- THE column this table exists to make mandatory. NOT NULL, with the reason in the
    -- migration rather than in a comment on a service method: a denominator is a claim
    -- about the world, and a claim with no source is a rumour that deflates every score
    -- on the instance invisibly. "I looked and there are 412" needs no URL; "I think
    -- there are about 400" needs to be refused, and both arrive at this column the same
    -- way, so only the schema can tell them apart.
    --
    -- uploader_id rather than a direct users FK, following 103's asserted_by: it is the
    -- convention the existing credentialed-actor code already uses.
    "source_id" UUID NOT NULL,

    -- Who asserted the total. Separate from source_id because the person making the
    -- claim and the artefact backing it are different questions, and a total whose
    -- author and source must be the same person cannot cite anyone else's list.
    "asserted_by" UUID NOT NULL,
    "asserted_at" TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),

    CONSTRAINT "expected_totals_total_positive"
        CHECK ("total" > 0),
    CONSTRAINT "expected_totals_entity_type_known"
        CHECK ("entity_type" IN ('performer', 'scene', 'studio', 'tag'))
);

-- One live total per entity. A second total for the same entity means the score divides
-- by whichever the query returns first, and which one that is depends on the plan --
-- the same silent-wrong-answer shape the unique index on 103 exists to prevent.
CREATE UNIQUE INDEX "index_expected_totals_entity"
    ON "expected_totals" ("entity_type", "entity_id");

-- Deliberately NOT indexed on source_id. Nothing in §7.24.2 reads "every total drawn
-- from this source", and an index nobody queries is write amplification on a table
-- whose whole population is small. If a later section needs it, the index is one line
-- and its absence is visible in the query plan rather than inferred.
--
-- NOT indexed on asserted_by for the same reason: "everything this user claimed" is not
-- a question §7.24.2 asks. The unique index above already serves the access pattern
-- that exists -- "what is this entity's denominator?" -- on its leading columns.
