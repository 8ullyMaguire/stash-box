-- Lint findings. Phase 3a (SPEC §7.24.4).
--
-- DROP, not a column-by-column reversal, for the reason 105's down file gives: this table
-- did not exist before this migration, so there is no prior state to restore, and a
-- hand-written reversal of five constraints is five chances to leave one behind.
--
-- The data loss is findings, not archive content. A dismissed alias collision is a
-- curator's decision, and a decision that is lost is re-derivable by re-running the
-- detector. Nothing in performers, performer_aliases or any of the four redirect tables
-- references this table, and the no-auto-merge firewall is unaffected: it held because
-- there is no path from a detector to a redirect, not because this table existed.
--
-- The detector set itself is Go code (internal/service/lint), so there is no registry row
-- to drop -- which is the practical argument for the Go registry over a TEXT column that
-- needed dropping.

DROP TABLE IF EXISTS "lint_quests";
