-- SPEC §7.25.5: the queries behind the theme's governance state.
--
-- Migration 112 created the four tables; these are the only way they are read and written.
-- Every comment here explains a NON-OBVIOUS decision rather than restating the SQL, because a
-- comment that repeats the query is a comment nobody reads and the wrong one to consult.

-- name: CreateThemeProposal :one
-- Record a pending change to the theme.
--
-- The diff is passed as JSONB rather than assembled from a child table: the guards reason
-- about the DELTA per taste key, and the key vocabulary belongs to elo.taste rather than to
-- this schema. Adding a taste key must not be a migration.
--
-- version is the theme version this proposes to BECOME, which is not necessarily current
-- version + 1 -- an admin may have applied a change while this proposal sat in its timelock,
-- and Apply checks that the base is still current before writing.
INSERT INTO instance_theme_proposal (version, name, diff, proposer)
VALUES (sqlc.arg(version), sqlc.arg(name), sqlc.arg(diff)::JSONB, sqlc.arg(proposer))
RETURNING *;

-- name: GetThemeProposal :one
-- One proposal by id, for the apply and veto paths.
SELECT * FROM instance_theme_proposal WHERE id = sqlc.arg(id);

-- name: ListOpenThemeProposals :many
-- The admin's veto queue: proposals that are neither applied nor vetoed.
--
-- The WHERE repeats the partial index's predicate exactly. That is deliberate -- the index is
-- partial on `NOT applied AND NOT vetoed`, so a query that did not match it would fall back
-- to a sequential scan while the index sat there looking correct.
SELECT * FROM instance_theme_proposal
WHERE NOT applied AND NOT vetoed
ORDER BY created_at DESC;

-- name: ListAppliedProposalsInWindow :many
-- Guard 2's rate-limit read: this proposer's applications inside the window.
--
-- `applied` is in the WHERE as well as riding the partial index, for the same reason. The
-- caller supplies the window boundary rather than this query naming a duration, because the
-- window is operator policy in Limits.RateWindow and duplicating it here would give the
-- guard two sources of truth.
SELECT * FROM instance_theme_proposal
WHERE proposer = sqlc.arg(proposer)
  AND applied
  AND applied_at > sqlc.arg(since)
ORDER BY applied_at DESC;

-- name: ApplyThemeProposal :one
-- Mark a proposal applied, stamping the time the rate limit reads.
--
-- applied_at is set from NOW() rather than passed in, so a caller with a skewed clock cannot
-- write an application time outside its own rate-limit window -- which would let one
-- proposer reset their own limit by supplying an old timestamp.
UPDATE instance_theme_proposal
SET applied = TRUE,
    applied_at = NOW()
WHERE id = sqlc.arg(id)
  AND NOT applied
RETURNING *;

-- name: VetoThemeProposal :one
-- The admin's veto (guard 3).
--
-- The `AND NOT vetoed` makes a second veto a no-op returning no rows rather than an error,
-- so a double-click cannot overwrite the first reason. An empty return is the caller's
-- signal that there was nothing to veto.
UPDATE instance_theme_proposal
SET vetoed = TRUE,
    veto_reason = sqlc.arg(reason)
WHERE id = sqlc.arg(id)
  AND NOT vetoed
RETURNING *;

-- name: DeleteAppliedThemeProposalsBefore :execrows
-- Housekeeping: applied proposals older than the retention window.
--
-- NOT the audit trail. instance_theme_audit is the record SPEC 7.25.5 guard 7 requires, and
-- this deletes only the working proposals table. The distinction matters -- an operator who
-- reads "we keep the theme's history" means the audit table, and pruning proposals must not
-- silently become pruning history.
DELETE FROM instance_theme_proposal
WHERE applied
  AND applied_at < sqlc.arg(before);

-- name: UpsertThemeDelegation :one
-- Grant or renew a delegation (guard 4).
--
-- ON CONFLICT DO UPDATE rather than insert-then-find-the-duplicate, because user_id is the
-- primary key specifically so a renewal is one statement. A read-then-write would race two
-- concurrent grants into two seats for one person.
--
-- granted_by uses sqlc.narg and a ::UUID cast, not sqlc.arg: it is NULL when the grant is
-- seeded rather than made by an admin. The first version wrote sqlc.granted_by, which is not
-- valid sqlc syntax and did not error -- sqlc generated the params struct WITHOUT the column
-- and the granter would have been dropped from every row, silently. A dropped audit field
-- beats a compile error, so the comment is here to stop anyone "simplifying" narg back.
INSERT INTO instance_theme_delegation (user_id, term_ends_at, granted_by)
VALUES (sqlc.arg(user_id), sqlc.arg(term_ends_at), sqlc.narg('granted_by')::UUID)
ON CONFLICT (user_id) DO UPDATE
    SET term_ends_at = EXCLUDED.term_ends_at,
        granted_by = EXCLUDED.granted_by,
        granted_at = NOW()
RETURNING *;

-- name: GetThemeDelegation :one
-- One user's delegation, for the guards that check expiry.
SELECT * FROM instance_theme_delegation WHERE user_id = sqlc.arg(user_id);

-- name: CountActiveThemeDelegations :one
-- Guard 4's seat cap.
--
-- Counts ALL rows rather than filtering on term_ends_at, which looks wrong until you read
-- the guard: TermLength bounds a delegation's life, and an expired one still occupies its
-- seat until an admin renews or removes it. Counting only unexpired rows would let the cap be
-- sidestepped by waiting terms out -- every expired delegate holding a seat that a new one
-- could then take, so the cap would bound nobody. The Go guard decides expiry against its
-- injected clock; this query is the seat count.
SELECT count(*) FROM instance_theme_delegation;

-- name: ListThemeDelegations :many
-- The admin's view of who currently holds a seat.
SELECT * FROM instance_theme_delegation
ORDER BY term_ends_at DESC;

-- name: DeleteThemeDelegation :execrows
-- Revoke a seat (guard 4). Returns the number of rows so the caller can tell a revocation
-- from a revoke of someone who held nothing.
DELETE FROM instance_theme_delegation WHERE user_id = sqlc.arg(user_id);

-- name: CreateThemeAuditEntry :one
-- Append to the trail SPEC 7.25.5 guard 7 requires.
--
-- user_id is nullable and ON DELETE SET NULL: an audit row must SURVIVE the user it
-- describes. Cascading the delete would erase exactly the rows that record what a departing
-- user did, which is the opposite of what an audit trail is for.
--
-- data is JSONB because AuditEntry.Data is a free-form map in Go; the closed CHECK on
-- `action` is what keeps the vocabulary honest, and a test asserts the CHECK and the Go
-- consts agree.
INSERT INTO instance_theme_audit (action, user_id, target_id, data, reason)
VALUES (sqlc.arg(action), sqlc.narg('user_id')::UUID, sqlc.narg('target_id')::BIGINT,
        sqlc.arg(data)::JSONB, sqlc.arg(reason))
RETURNING *;

-- name: ListThemeAuditEntries :many
-- The trail, newest first. Backs the admin's view and SPEC 7.26 phase E's CSV export.
SELECT * FROM instance_theme_audit
ORDER BY at DESC
LIMIT sqlc.arg(limit_count);

-- name: ListThemeAuditEntriesFor :many
-- Rows for one action, newest first -- how an operator reads "did this admin veto anything
-- unusual" without paging the whole trail.
--
-- Named List rather than Count: the first version was called CountThemeAuditEntriesFor while
-- selecting rows, so the generated method returned one InstanceThemeAudit and a caller
-- reaching for a tally would have got a row with no compiler error. The intent here is a
-- list, so the name says so.
SELECT * FROM instance_theme_audit
WHERE action = sqlc.arg(action)
ORDER BY at DESC
LIMIT sqlc.arg(limit_count);

-- name: SetUserGravityPreference :one
-- The user's own slider (SPEC 7.25.6).
--
-- NOT clamped here, and that is a decision rather than an omission. A SQL clamp function does
-- not exist in any migration (verified: no CREATE FUNCTION matches), and the first version of
-- this query invented one via sqlc.fn('clamp'), which sqlc correctly rejected. Clamping belongs
-- in Go for two reasons. config.ClampThemeShare is the single definition, and this query is a
-- second enforcement point that would have to track it. And the column CHECK already refuses an
-- out-of-range write, so a caller that skipped the accessor gets an ERROR rather than a
-- silently clamped row -- which is the better failure for a slider, where the user is about to
-- see the value they set.
--
-- ON CONFLICT DO UPDATE so moving the slider is one statement and cannot race two writes.
INSERT INTO user_gravity_preference (user_id, gravity)
VALUES (sqlc.arg(user_id), sqlc.arg(gravity))
ON CONFLICT (user_id) DO UPDATE
    SET gravity = EXCLUDED.gravity
RETURNING *;

-- name: GetUserGravityPreference :one
-- One user's slider.
--
-- The COALESCE is the no-row case: a user who has never touched the slider has no row, and
-- the spec's resting position is config.GetThemeDefault's. Returning the column default here
-- instead would be a second source for the same default -- the migration's own test asserts
-- the two agree, because a mismatch makes the slider depend on whether a row exists.
-- COALESCE over a LEFT JOIN on the primary key, which is shorter than the UNION ALL the first
-- version used and cannot disagree with it. The fallback arrives as a parameter because the
-- resting position is config.GetThemeDefault's value and this query must not know what it is.
SELECT COALESCE(p.gravity, sqlc.arg(fallback))::DOUBLE PRECISION AS gravity
FROM (SELECT 1) AS _
LEFT JOIN user_gravity_preference p
       ON p.user_id = sqlc.arg(user_id);

-- name: ListThemeVersions :many
-- The theme's version history (migration 111's table), newest first.
--
-- DISTINCT ON (version) because instance_theme is append-only by version and a re-applied
-- version would otherwise appear twice in a history view. Ordered version DESC then id DESC
-- so the DISTINCT ON picks the most recent row for each version -- the ordering inside
-- DISTINCT ON is load-bearing, not cosmetic.
SELECT DISTINCT ON (version) *
FROM instance_theme
ORDER BY version DESC, id DESC;

-- name: CreateThemeVersion :one
-- Append a new version of the theme. This is the ONLY write path to instance_theme.
--
-- Append-only, deliberately: SPEC 7.25.5 treats the theme's history as the record of who
-- decided what, and an UPDATE would rewrite the archive's own provenance. A correction is a new
-- version, not an edit of an old one.
--
-- The version number is supplied by the caller rather than computed here. max(version) + 1 is a
-- read-then-write and two concurrent admins applying changes would compute the same number and
-- one would fail on a duplicate key with no useful message. Letting the caller derive it from
-- the history it just read makes the collision a UNIQUE violation the transaction can retry,
-- and the version column carries a unique constraint so a lost update cannot silently produce
-- two rows claiming to be the live theme.
--
-- vector is JSONB for the same reason the proposal's diff is: the taste key vocabulary
-- belongs to elo.taste, and adding one must not be a migration.
INSERT INTO instance_theme (version, name, description, vector, g_max, max_step, created_by)
VALUES (sqlc.arg(version), sqlc.arg(name), sqlc.arg(description), sqlc.arg(vector)::JSONB,
        sqlc.arg(g_max), sqlc.arg(max_step), sqlc.narg('created_by')::UUID)
RETURNING *;

-- name: GetCurrentTheme :one
-- The theme in force: the highest version.
--
-- NOT ORDER BY id DESC. The two usually agree, and they stop agreeing the moment a version
-- is applied and then a correction is recorded against an earlier one -- and the instance's
-- live theme is the highest VERSION, because that is the semantic. Ordering by id would return
-- the correction and silently un-apply the version.
SELECT * FROM instance_theme ORDER BY version DESC, id DESC LIMIT 1;