-- Reverse of 112_theme_governance.
--
-- DROP TABLE rather than DELETE FROM: these hold governance state and an audit trail, and
-- the row counts are small enough that the distinction does not matter for the down path --
-- but a DELETE would leave the audit rows behind for no reason.
DROP INDEX IF EXISTS instance_theme_audit_recent_idx;
DROP TABLE IF EXISTS instance_theme_audit;
DROP TABLE IF EXISTS instance_theme_delegation;
DROP INDEX IF EXISTS instance_theme_proposal_open_idx;
DROP INDEX IF EXISTS instance_theme_proposal_rate_idx;
DROP TABLE IF EXISTS instance_theme_proposal;
DROP TABLE IF EXISTS user_gravity_preference;
