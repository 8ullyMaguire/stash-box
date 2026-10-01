-- Expected-total denominators. Phase 3a (SPEC §7.24.2).
--
-- The down file DROPS the table rather than trying to reverse the CREATE column by
-- column. Nothing here existed before this migration, so there is no prior state to
-- restore, and a hand-written reversal of six columns is six chances to write a down
-- migration that leaves a constraint behind. DROP is the honest reversal of CREATE.
--
-- The data loss is real and it is the accepted direction: expected totals are CLAIMS
-- (see the up file), and a claim is re-assertable. Rolling back drops the claims, not
-- the archive -- no edit, image, fingerprint or performer row references this table, and
-- nothing in the completion scorer fails when a denominator is missing, because a
-- missing denominator is the state §7.24.2 exists to make survivable.

DROP TABLE IF EXISTS "expected_totals";
