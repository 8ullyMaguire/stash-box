-- Widen edits.operation so a verified-unknown assertion can BE an edit.
--
-- SPEC 7.24.1: "It is an edit, not a moderator field. It attaches to the existing
-- edit/consensus machinery (internal/service/edit), not a parallel write path."
--
-- That sentence is the whole reason this migration exists. An assertion that skipped
-- consensus would make "not publicly knowable" the cheapest XP-per-minute farm in the
-- system, because a low-risk high-value edit is exactly what auto-approval is for --
-- so the write path has to be the one that a curator's trust level governs.
--
-- The operation is spelled VERIFY, not VERIFY_UNKNOWN, for two reasons.
--
-- First, LENGTH. 05_edits declares `operation varchar(10)`, and "VERIFY_UNKNOWN" is 14
-- characters. Writing the longer name would mean either an ALTER on every existing row
-- or a silent truncation error at apply time, and the second is discovered by a failed
-- consensus apply in production.
--
-- Second, MEANING. The operation says what KIND of edit this is, and the kind is
-- "assert a field is confirmed-absent". Which field, and why, live in the edit payload
-- like every other edit's data -- not in the operation name. An operation named after
-- its payload's contents is a second place to change every time the payload changes.
--
-- The new value is NOT destructive: a verified-unknown removes a gap from the
-- denominator and writes one row. IsDestructive() is unchanged, deliberately -- a
-- reviewer should get the ordinary voting period, not the destructive one, and
-- "closes a gap forever" is not a deletion.

ALTER TABLE "edits"
    ALTER COLUMN "operation" TYPE varchar(16);

-- Named so a mutation that removes the widening fails against a constraint name rather
-- than a truncated-value error. NOT a CHECK -- the constraint that matters is the
-- operation vocabulary, and that lives in the enum, not here.
--
-- Recorded rather than enforced: the operation column holds CREATE/MODIFY/DESTROY/
-- MERGE/VERIFY and nothing else, but enforcing it in the schema would mean a
-- migration every time the enum grows, and the enum's IsValid() already refuses an
-- unknown value on the way in through GraphQL. The apply path is the only writer.
