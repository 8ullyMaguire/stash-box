-- Draft queries

-- name: CreateDraft :one
INSERT INTO drafts (id, user_id, type, data, created_at)
VALUES ($1, $2, $3, $4, now())
RETURNING *;

-- name: DeleteDraft :exec
DELETE FROM drafts WHERE id = $1;

-- name: FindDraft :one
SELECT * FROM drafts WHERE id = $1;

-- name: FindDraftsByUser :many
SELECT * FROM drafts WHERE user_id = $1;

-- name: DeleteExpiredDrafts :exec
DELETE FROM drafts WHERE created_at <= (now()::timestamp - (INTERVAL '1 second' * $1));

-- name: UpdateDraft :one
-- Rewrite an EXISTING draft in place, the write half of autosave.
--
-- `created_at` IS DELIBERATELY NOT SET, and the absence is the point of the statement. `created_at` is
-- when the draft was FIRST started: it is what `Draft.created` means to a client and what
-- `DraftTimeLimit` has always measured from, and `DeleteExpiredDrafts` filters on it. Bumping it on
-- every save would silently extend a draft's life for as long as it kept being touched, so a draft
-- could outlive the retention policy forever -- and autosave is precisely the case where a draft is
-- touched repeatedly. An autosave rewrites CONTENT and leaves LIFETIME alone.
--
-- There is deliberately no `updated_at` column. Adding one means `ALTER TABLE drafts`, which sqlc
-- cannot parse in this schema (see the service method for what was ruled out), and that would block
-- `sqlc generate` and therefore the build. The cost is that a client cannot order its drafts by
-- recency of editing; the benefit is that the retention sweep this feature would otherwise have
-- quietly broken keeps working.
--
-- `user_id = $2` IN THE WHERE CLAUSE, and that is the whole security property of this query. The
-- resolver checks ownership first, but a check in Go and a constraint in the predicate are different
-- guarantees: this statement can only ever touch a row the caller already owns, so a bug in the
-- caller -- a missing check, a wrong user id read from the wrong context -- cannot turn autosave into
-- "rewrite anybody's draft". Autosave writes on a timer without a human confirming anything, so it is
-- the one write path here that nobody is watching when it runs.
--
-- The `RETURNING *` is so the caller learns whether the row was actually there. Zero rows means the id
-- belonged to someone else or to nothing, and the resolver answers that as "create a new draft" rather
-- than as an error: a client autosaving a draft another client already submitted should get a working
-- draft, not a failure.
UPDATE drafts
SET data = $3
WHERE id = $1
  AND user_id = $2
RETURNING *;
