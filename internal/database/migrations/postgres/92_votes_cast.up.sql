-- Votes cast, and the XP that pays for them. Phase 3a (SPEC §7.6, plan gate 9).
--
-- Plan gate 9: "Review-queue XP pays for the vote, not the outcome. Vote 'no' on an old
-- pending edit and confirm XP was still paid. (Firewall: §7.20's rule, third section.)"
--
-- A CITATION CORRECTION, because the plan points at the wrong section and following it
-- blindly would have built the wrong feature. The plan says "§7.20's rule, third section";
-- §7.20 is Vanguard, and its third section is the correction that vanguards do NOT get a
-- weighted vote on instance gravity. There is no XP-for-voting rule anywhere in the SPEC --
-- grepped for it.
--
-- The rule Gate 9 actually enforces is §7.6's: "Trust is earned through approved edits,
-- peer verification, VOTING CONSISTENCY, identification solves, curation quests, and
-- preservation contributions." Voting consistency is named as a trust INPUT and had no
-- mechanism behind it, which is precisely the gap this closes. The firewall's real content
-- is the negative space: XP must not pay for an OUTCOME, or "reject everything" becomes the
-- dominant strategy and the queue is worse than empty.
--
-- WHY A COLUMN, which migration 76's comment anticipated: "the rest exist now so that later
-- phases add a column rather than a second migration." Each counted kind owns a running
-- total, and a vote is a count the same way an applied edit is. A points-only kind (like
-- bounty_bonus) would instead move bonus_points, but a vote is not a magnitude -- it is an
-- event -- so a count is the honest shape, and "how many votes has this person cast" is a
-- question worth being able to answer.
--
-- THE WEIGHT IS DELIBERATELY SMALL. PointsPerKind pays 10 for an applied edit, and an
-- applied edit is verified, changed the archive, and cost real time. A vote is one of the
-- cheapest possible contributions -- one click -- so it cannot be worth a comparable amount
-- or the cheapest action in the system becomes the best one. At 2, roughly five applied
-- edits earn what one is worth, which is the ratio that keeps editing the better use of an
-- hour while still paying the vote at all.
--
-- IT IS NOT ZERO, and that is the load-bearing decision. A vote that pays nothing is not a
-- firewall, it is a message that reviewing is worthless -- and the people who read an edit
-- carefully enough to REJECT it are the ones the archive most needs. Paying only for
-- agreement selects for the agreeable. The rule is "pay for the JUDGEMENT", not "pay only
-- when you were right": an outcome-based reward cannot pay for a correct rejection, because
-- by the time the outcome is known the vote has already been cast.

ALTER TABLE "user_trust" ADD COLUMN "votes_cast" INTEGER NOT NULL DEFAULT 0;

-- A vote total is a COUNT, and a count cannot be negative. Not decoration: the rollup sums
-- deltas, so a reversal path writing a negative here would produce a score nobody could
-- reproduce from the log's positive contributions -- the same reason migration 81 guards
-- bonus_points.
ALTER TABLE "user_trust"
    ADD CONSTRAINT user_trust_votes_cast_nonnegative CHECK ("votes_cast" >= 0);

COMMENT ON COLUMN "user_trust"."votes_cast" IS
    'Votes cast, paid for the JUDGEMENT and not the outcome (plan gate 9). Counts accept '
    'and reject alike: a reward tied to the outcome cannot pay for a correct rejection, '
    'and paying only for agreement selects for the agreeable.';

-- WHY THIS FILE IS 92 AND NOT 110, which is the whole reason to read the filename. sqlc
-- parses migrations in LEXICAL filename order; golang-migrate RUNS them NUMERICALLY
-- (source/parse.go:22, Regex = ^([0-9]+)_). The two tools disagree about order, and for any
-- 3-digit number they disagree in the way that breaks. "110_votes_cast" sorts at position
-- 21, BEFORE "76_add_user_trust" at position 87, so sqlc modelled user_trust as absent:
--
--     110_votes_cast.up.sql:1:1: relation "user_trust" does not exist
--
-- while at runtime 110 executed last and worked perfectly -- column applied, nonnegative
-- guard fired. Only sqlc is unhappy, and it is unhappy about a table that plainly exists.
--
-- IT IS PURE LEXICAL ORDERING, WITH NO LENIENCY, and this correction matters because my
-- first explanation of the failure was wrong. I had assumed sqlc applies ALTER COLUMN TYPE
-- without the table being in its model, based on 104_widen_edit_operation sorting early and
-- parsing. Tested directly, an early-sorting ALTER TABLE ... ALTER COLUMN TYPE on
-- user_trust fails exactly as an ADD COLUMN does ("relation user_trust does not exist"), and
-- so does an early ADD COLUMN on edits from 01_initial. 104 parses only because `edits` is
-- created by 01_initial at lexical position 2, so the table is genuinely in the model by the
-- time 104 is read -- position, not statement type. Ordering is the entire story.
--
-- THE CONSEQUENCE, and it is arithmetic rather than judgement: NO digit-prefixed filename can
-- sort after "99_changes". Every candidate fails -- "9_" < "9_", "90_" < "99_" because '0'
-- (0x30) < '9' (0x39), "990_" and "9999_" likewise, and "1000" sorts at position 10 because
-- '1' < '7'. A non-numeric prefix would sort late, but golang-migrate's ^([0-9]+)_ REJECTS
-- it outright, and a migration the runtime cannot read is not a migration. Both tools refuse
-- every name, so the resolution cannot be a better number.
--
-- 92 IS THE ANSWER, and it is the only kind of number that works: a 2-digit version above
-- 76 sorts after 76 lexically ("9" > "7") and runs after 76 numerically, so user_trust
-- exists for sqlc AND for golang-migrate. It was the one free slot in 77..99. The cost is
-- that this migration's version is out of numeric sequence with 100_replicas through 109 --
-- which is harmless, because golang-migrate orders by NUMBER not by creation date, and 92
-- applies before all of them either way.
--
-- DO NOT "FIX" THIS NUMBER to a 3-digit one in a later phase. The failure is silent until
-- someone runs sqlc generate, and the error names a table that exists, so it reads as a
-- corrupt schema rather than an ordering problem. That cost an hour to establish; the note
-- is here so it costs the next person one minute.
--
-- Deliberately NOT a separate kind for accept-versus-reject. One kind, one weight, and the
-- two directions pay the same, because the moment they pay differently the cheaper direction
-- is the one everybody takes -- and "always reject" is always available while "always accept"
-- is bounded by the queue. Two weights would make reject strictly better and the queue would
-- fill with rejections nobody read.
--
-- The kind is added in Go (trust.KindVoteCast) rather than constrained here, matching
-- migration 81's reasoning: trust_events.kind is deliberately free text so a new kind does
-- not require a migration, and an unknown kind is recorded and ignored by the rollup, which
-- is correct behaviour for a kind a future version introduces. The CHECK that matters is on
-- user_trust, and it is the nonnegative guard above.
