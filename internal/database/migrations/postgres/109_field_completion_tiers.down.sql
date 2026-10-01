-- Diminishing-returns tiers and the bounty pricing audit. Phase 3a (SPEC §7.24.3).
--
-- Two tables, dropped child-first, for the reason 105's down file gives: neither existed
-- before this migration, so there is no prior state to restore, and a hand-written reversal
-- of two tables with six constraints is six chances to leave a constraint behind.
--
-- bounty_pricing_audit goes first. It is the child of authored_quests and users by foreign
-- key, so dropping it first is required rather than tidy.
--
-- NO SUBMISSIONS ARE LOST. field_completion_tiers is DERIVED state -- it records how many
-- times a field has been filled, which is recomputable from trust_events, and a curator who
-- disappears takes their tier with them. bounty_pricing_audit is the historical record of a
-- promise, and it goes with the promise: that is the correct direction for a table whose
-- whole content is "who offered what".
--
-- The firewall survives the rollback. ON DELETE RESTRICT from authored_quests to this
-- table held because the constraint exists, and after a DROP the constraint is gone -- but
-- so is every row that depended on it, and no locator, no suggestion and no author survives
-- to be leaked. A rolled-back §7.24.3 leaves the archive exactly as it was.

DROP TABLE IF EXISTS "bounty_pricing_audit";
DROP TABLE IF EXISTS "field_completion_tiers";
