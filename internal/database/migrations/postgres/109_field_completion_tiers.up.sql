-- Diminishing returns per (entity, field), and the bounty pricing audit. Phase 3a
-- (SPEC §7.24.3, plan gates 7 and 8).
--
-- §7.24.3's table, the two rows marked "new rule":
--
--   | No payout for confirming your own edit | **new rule** | absent today |
--   | Diminishing returns per entity         | **new rule** | absent today |
--
-- and plan gate 8: "Two users complete the same (entity, field) gap; confirm the second
-- payout is strictly less than the first."
--
-- THE REASON A TABLE IS NEEDED AT ALL, because this could have been computed. A payout is
-- currently a function of (kind, delta) with no memory of what came before, so the second
-- and fifth curator to fill one birthdate are paid exactly what the first was. The value of
-- a field falls as it is filled: the first person to supply a studio's founding date did
-- work the other four did not, and paying them equally says the archive values the fourth
-- contribution as much as the first, which is false and is the reason the archive's
-- easiest fields get farmed first.
--
-- WHY IT IS A SEPARATE TABLE AND NOT A COLUMN, which is the decision worth stating. The
-- alternative is counting trust_events by (entity_type, entity_id, field) -- the events
-- already carry the entity. That was rejected for two reasons: a COUNT over the event log
-- is O(events for that entity) on the read path of every award, and the count is not what
-- the formula needs anyway. The formula needs a MULTIPLIER, and a multiplier has to be
-- somewhere an operator can reason about and a test can pin. Storing the achieved tier makes
-- the decision auditable after the fact: "this curator was paid at tier 3" is a fact, where
-- "this curator was paid 0.4 x base" is a recomputation nobody can check.
--
-- THE CURVE. Each successive completion of one (entity, field) is worth strictly less:
--
--   tier 1 -> 100% of base
--   tier 2 ->  60%
--   tier 3 ->  30%
--   tier 4 ->  10%
--   tier 5+ ->   0%   -- the field is DONE, and further work on it earns nothing
--
-- Strictly decreasing, and reaching zero, for two reasons. Strictly decreasing is the gate:
-- a curve that is not strictly decreasing cannot be tested by "the second payout is less
-- than the first" and would not be diminishing at all. Reaching zero is the honest
-- statement that a completed field is not a field with more work on it -- and it is what
-- stops an archive's most-adopted performer from being worth the same to the hundredth
-- curator as to the first, which is precisely the farm the closing is designed to prevent.
--
-- The percentages are a floor-and-decay curve rather than a curve with a knee, for the same
-- reason 7.24.16's decay is linear: a moderator asking "why was this curator paid 30%" needs
-- an answer that is a number in a table, not a function they have to hold in their head.
-- They live in one exported map for the same reason PointsPerKind does.
--
-- NO FLOOR ON THE PAYOUT, and that is deliberate rather than an oversight. A curator who
-- fills the fourth field on an entity still did the work, and §7.20's rule is that XP pays
-- for the VOTE and the WORK, not for being unusual. The zero tier is about the bounty --
-- there is no more value in this field -- not about the contribution being worthless, and
-- conflating the two would be a statement about the curator rather than about the field.

CREATE TABLE "field_completion_tiers" (
    "id" UUID PRIMARY KEY,

    -- The same polymorphic (entity_type, entity_id) shape as 103 and 105, for the same
    -- reason 77 gives: a column per entity type means every new type needs a migration.
    "entity_type" VARCHAR(32) NOT NULL,
    "entity_id" UUID NOT NULL,

    -- The qualified field name, dotted, exactly as 103 spells it. Reusing 103's spelling
    -- rather than inventing a second one is the point: "date" on a scene and "date" on a
    -- performer are different fields, and two migrations that each invented their own
    -- vocabulary would be two places to look when they disagreed.
    "field" VARCHAR(64) NOT NULL,

    -- How many DISTINCT curators have completed this (entity, field). The word distinct is
    -- load-bearing: the same person filling the same field from two accounts, or re-filling
    -- it after an edit is reverted, must not advance the tier, or the curve is defeated by
    -- creating accounts.
    "completions" INTEGER NOT NULL DEFAULT 0,

    -- The tier this field has reached, which is completions clamped to the curve's length.
    -- STORED rather than derived because the payout decision is an auditable fact: "paid at
    -- tier 3" should be a row, not a recomputation.
    "tier" INTEGER NOT NULL DEFAULT 0,

    -- The curator who most recently advanced this field, and ONLY that one.
    --
    -- This is not a history and is not meant to be: it is the guard that makes completions
    -- a count of PEOPLE. The ON CONFLICT clause in internal/queries/sql/award_tiers.sql
    -- advances the count only when last_curator differs from the incoming curator, so one
    -- person cannot walk the curve to the zero tier by completing the same field twice --
    -- from a second account, or by re-supplying a field after an edit is reverted.
    --
    -- A single column is sufficient BECAUSE the guard refuses the increment whenever the
    -- stored curator matches. Storing only the most recent curator loses no information the
    -- guard needs: the moment a DIFFERENT curator arrives they overwrite it, and from then
    -- on the original curator could advance the count again -- which is a real limitation
    -- and is bounded by tier 5 reaching zero anyway, after which no further payout exists.
    --
    -- A join to trust_events would answer the same question exactly and would cost a scan
    -- of the event log on every award. This is a constant-time read of a guard, and the
    -- trade is deliberate.
    --
    -- NULLABLE, and that is the first-completion case: a row created by the first curator
    -- has this set, but the DEFAULT 0 row created by a backfill has no curator and cannot
    -- be advanced by anyone until a real curator completes it.
    "last_curator" UUID,
    FOREIGN KEY ("last_curator") REFERENCES "users" ("id") ON DELETE SET NULL,

    "updated_at" TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),

    CONSTRAINT "field_completion_tiers_completions_nonnegative"
        CHECK ("completions" >= 0),
    -- The tier can never exceed the completions that earned it. Without this, a bug that
    -- wrote tier=5 with completions=1 would be invisible until somebody's payout was wrong.
    CONSTRAINT "field_completion_tiers_tier_within_completions"
        CHECK ("tier" <= "completions"),
    -- A row with completions but no curator is a backfill artefact, and it must not be
    -- allowed to look like a real completion: the guard in the ON CONFLICT clause reads
    -- last_curator, and a NULL there would be IS DISTINCT FROM every curator, so the
    -- backfilled row would let the next curator through as if the field were untouched.
    -- Requiring the curator whenever anything has been completed keeps the two consistent.
    CONSTRAINT "field_completion_tiers_completion_has_curator"
        CHECK ("completions" = 0 OR "last_curator" IS NOT NULL),
    CONSTRAINT "field_completion_tiers_entity_type_known"
        CHECK ("entity_type" IN ('performer', 'scene', 'studio', 'tag')),
    -- chr(), not char(): `char` is a TYPE name, so char(9) is a syntax error. And the
    -- explicit character set, because trim(x) with one argument strips SPACES ONLY -- a
    -- field of one tab would pass a length(trim(x)) > 0 check while being blank. Same hole
    -- as 103, recorded there too.
    CONSTRAINT "field_completion_tiers_field_not_blank"
        CHECK (length(trim("field", ' ' || chr(9) || chr(10) || chr(13))) > 0)
);

-- One row per (entity, field), which is what makes the tier a property OF THE FIELD rather
-- than of a contribution. Without it, two curators completing one field would each insert
-- their own row and both read tier 1, and the curve would not exist.
CREATE UNIQUE INDEX "index_field_completion_tiers_entity_field"
    ON "field_completion_tiers" ("entity_type", "entity_id", "field");


-- THE PRICING AUDIT, plan gate 7: "100_bounty_pricing_audit must have a row per authored
-- bounty with a suggested_price and final_price; a row whose authored_by is NULL fails the
-- build."
--
-- Gate 7's parenthetical is the firewall and it is in the SCHEMA, not in a test: an
-- authored bounty with no author is a bounty nobody promised, and §7.24.3's re-route is
-- built on the promise ("an operator -- or a curator whose trust level permits authoring --
-- authors the quest"). Without the NOT NULL, a generator could write rows here and the
-- "the generator never reads authored_quests" rule would have nothing to stop it.
--
-- WHY A TABLE AND NOT A VIEW ON authored_quests: the SUGGESTED price is a computed value
-- that did not exist when the quest was authored, and a view cannot hold a value that is
-- not in the row it reads. Storing it also makes the override auditable -- the whole point
-- of the feature is that an author may depart from the suggestion, and a system that
-- recomputed the suggestion on read could not tell an override from a stale formula.
--
-- final_price is NOT NULL and differs from suggested_price in exactly one way that matters:
-- it is what was actually offered, and it is what the curator was shown. award.go already
-- refuses to re-read a bounty at payment time for the same reason.

CREATE TABLE "bounty_pricing_audit" (
    "id" UUID PRIMARY KEY,

    -- The quest this prices. UNIQUE: one audit row per bounty, because two rows for one
    -- quest means two suggested prices and the question "what was this quest offered at"
    -- has two answers.
    "quest_id" UUID NOT NULL UNIQUE,
    FOREIGN KEY ("quest_id") REFERENCES "authored_quests" ("id") ON DELETE CASCADE,

    -- The formula's answer, before the author had a say.
    "suggested_price" INTEGER NOT NULL,

    -- What was actually offered. NOT NULL, and the pair is only meaningful together: an
    -- audit row with no final price records a suggestion nobody acted on, which is not a
    -- bounty.
    "final_price" INTEGER NOT NULL,

    -- Who promised it. NOT NULL IS THE FIREWALL -- see above. ON DELETE SET NULL would
    -- defeat it, so this is RESTRICT: a quest whose author has been deleted cannot be
    -- silently repriced by the row outliving them, and deleting a user who authored a
    -- bounty is refused rather than quietly erasing the promise.
    "authored_by" UUID NOT NULL,
    FOREIGN KEY ("authored_by") REFERENCES "users" ("id") ON DELETE RESTRICT,

    "created_at" TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),

    -- Both prices are the same shape of bound as authored_quests.bounty_points, and the
    -- bound is repeated rather than referenced: the audit is the historical record, so it
    -- must stay readable even if the quest's own rule is later relaxed. A ceiling that
    -- moved with the quest would rewrite history.
    CONSTRAINT "bounty_pricing_audit_suggested_nonnegative"
        CHECK ("suggested_price" >= 0),
    CONSTRAINT "bounty_pricing_audit_final_bounded"
        CHECK ("final_price" >= 0 AND "final_price" <= 10000)
);

-- "Every audit row for one author" -- the review question behind a curator's authoring
-- history. Not served by the UNIQUE on quest_id, which leads with quest_id.
CREATE INDEX "index_bounty_pricing_audit_author"
    ON "bounty_pricing_audit" ("authored_by");

-- NOT NULL on authored_by also means the index above is on a NOT NULL column, so it can
-- answer both "all bounties by this author" and "bounties NOT by this author" without a
-- partial predicate -- which is the query that catches a row with no author, if one ever
-- existed.
