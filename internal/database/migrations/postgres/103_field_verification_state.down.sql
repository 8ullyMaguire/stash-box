-- Phase 3a (SPEC §7.24.1). Reverse order: the revocation table FKs the state table.

DROP TABLE IF EXISTS "field_verification_revocation";
DROP TABLE IF EXISTS "field_verification_state";
