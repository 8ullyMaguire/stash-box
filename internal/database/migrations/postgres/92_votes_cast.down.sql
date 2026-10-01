-- The votes_cast rollup column. Phase 3a (plan gate 9).
--
-- The votes_cast column is a CACHE: every point in it is reproducible by replaying
-- trust_events, and RebuildLevels exists precisely to do that. Dropping the column
-- therefore loses a derived number, not a record -- the vote events stay in trust_events,
-- and re-adding the column plus a rebuild restores the total exactly.
--
-- The vote events themselves are NOT touched, so no reviewer's work is erased and no
-- history is rewritten. A rolled-back gate 9 leaves the archive as it was, which is the
-- correct direction for a change whose content is a reward.
--
-- IF EXISTS on both, because the constraint is an artefact of this migration and a
-- half-applied rollback (constraint dropped, column not) should still converge.
--
-- See 92_votes_cast.up.sql for why this version number is 92 rather than a 3-digit one --
-- it is a lexical-ordering constraint imposed by sqlc, and renumbering it breaks
-- generation in a way that names a table that exists.

ALTER TABLE "user_trust" DROP CONSTRAINT IF EXISTS user_trust_votes_cast_nonnegative;
ALTER TABLE "user_trust" DROP COLUMN IF EXISTS votes_cast;
