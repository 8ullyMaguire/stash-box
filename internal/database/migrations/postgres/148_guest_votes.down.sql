DROP INDEX IF EXISTS edit_votes_edit_guest_id_idx;
ALTER TABLE edit_votes DROP COLUMN IF EXISTS guest_id;
