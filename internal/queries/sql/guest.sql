-- Every column that carries a guest identity must be handled by the fold.
-- A hand-kept list drifts the first time a migration lands, so the database
-- schema itself is the authority here.
-- name: ListGuestIdentityColumns :many
SELECT table_name::text AS table_name, column_name::text AS column_name
FROM information_schema.columns
WHERE table_schema = 'public' AND column_name = 'guest_id'
ORDER BY table_name;

-- A user may already have voted on the same edit. The guest's vote is dropped
-- rather than duplicating the account's decision.
-- name: DeleteGuestVoteWhenUserAlreadyVoted :exec
DELETE FROM edit_votes g USING edit_votes u
WHERE g.guest_id = $1 AND u.user_id = $2 AND u.edit_id = g.edit_id;

-- name: FoldGuestVotesToUser :exec
UPDATE edit_votes SET user_id = $2, guest_id = NULL WHERE guest_id = $1;
