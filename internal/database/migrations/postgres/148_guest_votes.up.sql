ALTER TABLE edit_votes ADD COLUMN guest_id TEXT;

CREATE UNIQUE INDEX edit_votes_edit_guest_id_idx
    ON edit_votes (edit_id, guest_id)
    WHERE guest_id IS NOT NULL;
