-- Phase 3a §7.24.1. Verified-unknown assertions.
--
-- Every READ in this file excludes revoked assertions, and that is not a detail that
-- can be left to each caller: "the assertion exists" and "the assertion currently
-- stands" are different facts (a consensus edit can be voted down), and a query that
-- forgets the revocation filter will report a rejected assertion as suppressing a
-- gap. §7.24.1's whole value is that a suppressed gap is a promise, so a query that
-- over-reports is the dangerous direction.
--
-- Mutation testing is what forced that decision to be explicit: a mutation removing
-- the revocation filter survived a suite that had tested only the unrevoked case.

-- name: CreateFieldVerification :one
INSERT INTO field_verification_state (
    id, entity_type, entity_id, field, reason_code, asserted_by, source_id
) VALUES (
    @id, @entity_type, @entity_id, @field, @reason_code, @asserted_by,
    sqlc.narg('source_id')::uuid
)
RETURNING *;

-- name: GetFieldVerification :one
SELECT
    v.id, v.entity_type, v.entity_id, v.field, v.reason_code, v.asserted_by,
    v.asserted_at, v.source_id
FROM field_verification_state v
WHERE v.entity_type = @entity_type
  AND v.entity_id = @entity_id
  AND v.field = @field
  AND NOT EXISTS (
      SELECT 1 FROM field_verification_revocation r WHERE r.verification_id = v.id
  );

-- name: ListFieldVerifications :many
SELECT
    v.id, v.entity_type, v.entity_id, v.field, v.reason_code, v.asserted_by,
    v.asserted_at, v.source_id
FROM field_verification_state v
WHERE v.entity_type = @entity_type
  AND v.entity_id = @entity_id
  AND NOT EXISTS (
      SELECT 1 FROM field_verification_revocation r WHERE r.verification_id = v.id
  )
ORDER BY v.field;

-- There is deliberately NO DeleteFieldVerification.
--
-- An assertion is withdrawn by RevokeFieldVerification, not by DELETE. The edit
-- trail's value is that it keeps history: an assertion voted down must still be
-- visible as an assertion that was voted down, and a hard delete would make the
-- consensus record describe a state the database never held.
--
-- The one case a delete would serve -- an edit that was never applied -- does not
-- arise here, because this table is only ever written by the APPLY path in
-- internal/service/edit. A draft lives in the edits table until consensus accepts it;
-- there is no unapplied row here to clean up.

-- name: RevokeFieldVerification :one
INSERT INTO field_verification_revocation (id, verification_id, revoked_by)
VALUES (@id, @verification_id, @revoked_by)
ON CONFLICT (verification_id) DO NOTHING
RETURNING *;

-- name: GetFieldVerificationRevocation :one
SELECT *
FROM field_verification_revocation
WHERE verification_id = @verification_id;

-- name: ListFieldVerificationsAssertedBy :many
SELECT
    v.id, v.entity_type, v.entity_id, v.field, v.reason_code, v.asserted_by,
    v.asserted_at, v.source_id
FROM field_verification_state v
WHERE v.asserted_by = @asserted_by
ORDER BY v.asserted_at DESC;