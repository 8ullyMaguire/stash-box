-- Lint findings. Phase 3a (SPEC §7.24.4).
--
-- §7.24.4 in full:
--
--	"Each detector is a **named SQL query emitting quest candidates**, against tables
--	 that already exist ... alias collisions against the performer alias table ...
--
--	 **Alias collisions emit quests and never auto-merge.** The merge path is the
--	 existing consensus flow in `internal/service/edit`, which already writes all four
--	 redirect tables (7.24.1's sibling -- see the audit row below)."
--
-- ONE TABLE, NOT TWO, and the draft of this migration had two. It also had a lint_detectors
-- table with a `sql TEXT` column storing each detector's query as operator-editable text.
-- That was wrong for two reasons that are worth recording, because the second is not
-- obvious:
--
-- 1. A query stored as TEXT is not compiled. Nothing type-checks it, so a typo is a
--    runtime error the first time a nightly pass runs, and -- worse -- it is a runtime
--    error that looks like a detector which found nothing.
--
-- 2. §9.2 REQUIRES codegen to be reproducible and the tree clean. A detector living in
--    Go with its SQL in internal/queries/sql/ is covered by that automatically. A
--    detector living in the database is invisible to the gate that exists to catch
--    exactly this class of drift, and a rule the house's own quality gate cannot see is
--    not a rule.
--
-- So the detector set is a Go registry (internal/service/lint), its SQL is compiled by
-- sqlc like every other query in the tree, and this table holds what the detectors
-- FOUND. That is the split §7.24.4 actually needs: the queries are code and are reviewed
-- as code; the findings are data and are instance state.
--
-- THE FIREWALL, and the reason a finding is a row here rather than an edit. A finding goes
-- to lint_quests, and lint_quests has no column that any redirect table reads. A merge is
-- a consensus vote in internal/service/edit. If a detector could write a redirect, "emits
-- quests and never auto-merges" would be a comment rather than a constraint -- so the
-- separation is structural: there is no path from a detector to a merge, and the property
-- does not depend on anyone remembering to check.

CREATE TABLE "lint_quests" (
    "id" UUID PRIMARY KEY,

    -- Which detector raised this. NOT a foreign key: the detector set is Go code, so
    -- there is no row to reference, and a foreign key to a registry that is versioned in
    -- git would make a code rename look like data loss.
    --
    -- The CHECK is the compile-time guarantee §9.2 cannot give a TEXT column. Adding a
    -- detector is a migration, which is the correct friction: a new detector is new code
    -- and deserves a review, and the vocabulary of detectors is closed so a typo is
    -- refused at the insert rather than inventing a detector nobody implemented.
    "detector" VARCHAR(64) NOT NULL,

    -- The pair, both sides, so either can be dismissed and neither is privileged. A
    -- collision is symmetric -- "A" does not collide INTO "B" -- and storing only the
    -- lower id would make the other performer invisible to the query that dismisses it.
    "entity_type" VARCHAR(20) NOT NULL,
    "entity_id" UUID NOT NULL,
    "collides_with" UUID NOT NULL,

    -- What the detector saw: the shared alias, the duplicate URL, the conflicting tag.
    -- Kept as text at emission time rather than recomputed, so a finding still explains
    -- itself after the data changes underneath it.
    "detail" TEXT,

    "status" VARCHAR(16) NOT NULL DEFAULT 'open',
    "claimed_by" UUID,
    FOREIGN KEY ("claimed_by") REFERENCES "users" ("id") ON DELETE SET NULL,

    "created_at" TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),

    -- A thing cannot collide with itself, and this is NOT decoration. The existing
    -- unique(performer_id, alias) on performer_aliases is CASE SENSITIVE -- there is no
    -- citext and no LOWER() index -- while the search path normalises with
    -- strings.ToLower (internal/service/performer/service.go:401). So ONE performer CAN
    -- hold both 'Jane Doe' and 'jane doe', which are different rows and the same string
    -- to every user looking that performer up. A self-join on the normalised alias
    -- produces exactly that pair, and without this constraint the detector would ask a
    -- curator to merge a performer with themselves.
    CONSTRAINT "lint_quests_no_self_collision" CHECK ("entity_id" <> "collides_with"),

    -- The detector vocabulary, closed. See the note on `detector` above for why this is
    -- a CHECK rather than a foreign key to a registry table.
    CONSTRAINT "lint_quests_detector_known"
        CHECK ("detector" IN ('alias_collision', 'duplicate_url', 'conflicting_tags',
                              'scene_before_studio', 'low_resolution_cover')),

    -- A claim names its claimer, and the two are set together or not at all. Mirrors
    -- authored_quest_items' pairing: a claim is a statement by a person, and a person who
    -- left cannot still be working on it.
    --
    -- THE 'dismissed' BRANCH ALLOWS A CLAIMER, and that is a correction. The first draft
    -- of this CHECK read
    --
    --     (claimed_by IS NULL AND status IN ('open', 'dismissed', 'resolved'))
    --  OR (claimed_by IS NOT NULL AND status = 'claimed')
    --
    -- which is the intuitive shape and it is WRONG: it says a dismissed finding has no
    -- claimer, so a curator who dismisses a collision cannot be recorded as having
    -- dismissed it. The gate caught this by failing -- DismissLintQuest sets claimed_by
    -- while moving to 'dismissed', and the constraint refused the curator's own decision.
    --
    -- Recording the dismisser matters for the same reason the vote ledger records voters:
    -- "somebody dismissed this" and "a curator said these are two people" are different
    -- claims, and only the second is a reason to keep it dismissed. A dismissal with no
    -- author is an unexplained absence.
    --
    -- The invariant that actually matters is therefore one-directional: YOU CANNOT BE
    -- CLAIMED WITHOUT A CLAIMER. Nothing requires a claimer for the terminal states,
    -- because a finding can reach 'dismissed' by a moderator deciding it was never a
    -- collision, and 'resolved' can be set by a detector run rather than by a person.
    CONSTRAINT "lint_quests_claim_is_pairwise"
        CHECK (claimed_by IS NOT NULL OR status <> 'claimed'),
    CONSTRAINT "lint_quests_status_known"
        CHECK ("status" IN ('open', 'claimed', 'dismissed', 'resolved'))
);

-- Dedupe, and the reason a detector can be run nightly. Without it every run re-emits
-- every finding, the table grows without bound, and the queue length stops describing the
-- work. The unique index covers the case, so the exclusion is decided by the DATABASE and
-- not by a read-then-write race between two concurrent nightly runs.
--
-- The pair is stored in a normalised order by the service (see ordered() in
-- internal/service/lint/service.go). An index cannot do that: it constrains the tuple,
-- not its permutation, so a symmetric pair inserted in both orders is two rows for one
-- finding -- and which order a detector emits is an accident of its query plan.
CREATE UNIQUE INDEX "index_lint_quests_finding"
    ON "lint_quests" ("detector", "entity_type", "entity_id", "collides_with");

-- The queue read: "what is open, oldest first". Partial on status = 'open' because
-- dismissed and resolved findings accumulate forever and are never re-queued, so a full
-- index is mostly history answering a query nobody asks.
CREATE INDEX "index_lint_quests_open"
    ON "lint_quests" ("created_at")
    WHERE "status" = 'open';

-- NOT indexed on detector alone: index_lint_quests_finding already leads with it, and
-- "every finding of one detector" is served by that index's leading column.
