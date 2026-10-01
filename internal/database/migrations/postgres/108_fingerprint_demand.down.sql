-- Fingerprint demand table and its index. Phase 3a (SPEC §7.24.5).
--
-- DROP TABLE. The demand rows are a derived aggregate -- every one of them is recomputable
-- from scene_fingerprints -- so there is no data here that the archive cannot rebuild, and
-- the correct reversal of a table is to drop it rather than to empty it.
--
-- The index is dropped explicitly, and the ORDER MATTERS. Postgres will not drop
-- index_scene_fingerprints_fingerprint_user with fingerprint_demand, because the index is
-- on scene_fingerprints and that table is untouched here. A reversal that dropped only the
-- table would leave behind an index no query uses, and the next migration would inherit a
-- silent extra index on the hottest submissions table in the schema.
--
-- No submissions are lost: scene_fingerprints is not touched, so a rolled-back 7.24.5
-- leaves the archive exactly as it was -- the correct direction for a change whose entire
-- content is a restriction on what may be exposed.

DROP TABLE IF EXISTS "fingerprint_demand";
DROP INDEX IF EXISTS "index_scene_fingerprints_fingerprint_user";
