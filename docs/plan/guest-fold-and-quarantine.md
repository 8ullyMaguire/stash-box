# Plan — GS-2 fold and quarantine for signed guest votes

Spec: `docs/SPEC-guest-fold-and-quarantine.md`. Owner decisions D12–D14. Strict RED→GREEN.
All paths relative to `/home/alvaro/code-local/go/stash-box`.

## Step 1 — RED: quarantine in the tally

`internal/service/edit/count_guest_test.go` (package edit):

```go
func TestCountVotesIgnoresQuarantinedGuestVotes(t *testing.T) {
    votes := []models.EditVote{
        {Vote: models.VoteTypeEnumAccept.String()},
        {Vote: models.VoteTypeEnumAccept.String(), GuestID: strPtr("g1")},
    }
    accept, reject := countVotes(votes)
    if accept != 1 || reject != 0 { t.Fatalf("guest vote was counted: %d/%d", accept, reject) }
}
```

First add `GuestID *string` to `models.EditVote` and to `converter.EditVoteToModel` so the test
compiles; this is fixture plumbing, not the behavior under test. Run
`go test ./internal/service/edit/ -run TestCountVotesIgnores -count=1` and confirm RED on the
assertion (accept 2, want 1), not on a type error.

GREEN: in `countVotes`, `continue` when `vote.GuestID != nil`. Verify targeted test.

## Step 2 — RED: fold queries and service

Create `internal/queries/sql/guest.sql`:

```sql
-- name: ListGuestIdentityColumns :many
SELECT table_name, column_name FROM information_schema.columns
WHERE table_schema = 'public' AND column_name = 'guest_id'
ORDER BY table_name;

-- name: DeleteGuestVoteWhenUserAlreadyVoted :exec
DELETE FROM edit_votes g USING edit_votes u
WHERE g.guest_id = $1 AND u.user_id = $2 AND u.edit_id = g.edit_id;

-- name: FoldGuestVotesToUser :exec
UPDATE edit_votes SET user_id = $2, guest_id = NULL WHERE guest_id = $1;
```

Run `sqlc generate`. Add `internal/service/user/fold_test.go` (package user, unit): a fake
`queries.Queries` is unnecessary; test the pure completeness predicate separately:

```go
func TestGuestFoldRefusesAnUnhandledColumn(t *testing.T) {
    cols := []queries.ListGuestIdentityColumnsRow{{TableName:"edit_votes"}, {TableName:"future"}}
    if err := validateGuestColumns(cols); err == nil { t.Fatal("unhandled guest_id column accepted") }
}
```

RED with undefined `validateGuestColumns`, then GREEN: allow exactly `edit_votes`.

## Step 3 — GREEN: fold in the activation transaction

- `internal/service/user/fold.go`:
  - `func validateGuestColumns(rows []queries.ListGuestIdentityColumnsRow) error` — accepted set
    `{"edit_votes"}`, error names every unhandled table.
  - `func FoldGuestVotes(ctx context.Context, tx *queries.Queries, guestID string, userID uuid.UUID) error`
    — validate columns, delete duplicates, update the rest. Export it so an integration test can
    prove idempotency; production caller is `ActivateNewUser` only.
- `internal/service/user/service.go` `ActivateNewUser`: after `createUser` succeeds and before the
  activation token is deleted, call
  `if guestID, ok := auth.GuestID(ctx); ok { FoldGuestVotes(ctx, tx, guestID, user.ID) }`.
  No trust service call anywhere in this path.
- `internal/gates/gates.go`: mark `guest_upload_quarantine` enforced with
  `edit.countVotes + user.ActivateNewUser`.

Verify: `go build ./...`, `go test ./internal/service/user/ ./internal/service/edit/ -count=1`.

## Step 4 — RED→GREEN: integration proof

`internal/api/guest_fold_integration_test.go` (build tag integration):

1. Admin creates a pending tag edit.
2. Guest context votes once with guest ID `g-<counter>`; assert row has `user_id` NULL and
   `guest_id` set.
3. Assert `{ edit { votes } }` tally excludes it by calling `countVotes` on rows from
   `GetEditVotes` — or directly assert `edit.votes` count is 0 while guest row exists.
4. Register and activate a new user with a context carrying `auth.ContextGuestID = g-<counter>`.
5. Read the row back: `user_id` = new account, `guest_id` NULL. Assert a second `FoldGuestVotes`
   with the same ID changes nothing.
6. Create a temp table with a `guest_id` column, run `FoldGuestVotes` again, expect an error naming
   the unhandled table; drop it in cleanup.

Run `go test -tags=integration -p 1 ./internal/api/ -run TestGuestVoteFoldsAtActivation`.

## Step 5 — verification and deploy

```bash
gofmt -l internal/models internal/converter internal/queries internal/service/edit internal/service/user internal/api
go build ./... && go vet ./internal/service/edit/ ./internal/service/user/ ./internal/api/ ./internal/gates/
go test -tags=integration -p 1 -count=1 ./...
```

Deploy uses the established procedure: backup, frontend build, host Go 1.27.4 build, atomic
rename, restart, live probe. No migration is needed (148 already added `guest_id`).
New live checks: `/dna.json` shows `guest_upload_quarantine: true` and `moderation: false`;
existing anonymous read/me/browser walk unchanged.

## Rejected alternatives

- No guest-upload quota: guests cannot upload.
- No curator approval after fold: owner chose automatic fold.
- No jury: owner dismissed GS-5 altogether (D14).
- No extra quarantine flag: `guest_id IS NOT NULL` is the single state.

## Verification run (2026-11-28)

- RED `countVotes` reported `accept=2, want 1`; GREEN after the guest guard. Mutating the guard back
  out made the test fail again, so it is not a vacuous assertion.
- RED integration reported `fold left the vote with no user`; GREEN after wiring the fold into
  `ActivateNewUser`. The test also asserts zero `trust_events` for the new account, idempotency and
  refusal on a new unhandled `guest_id` column.
- `go build ./...` clean; `go vet` on affected packages clean; `gofmt -l` empty.
- `go test -tags=integration -p 1 -count=1 ./...` exit 0, 69 ok packages, no FAIL.
- Live deploy and probe recorded in `docs/evidence/2026-11-28-deploy-config-diff.md`.
