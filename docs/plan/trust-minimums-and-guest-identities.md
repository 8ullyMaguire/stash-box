# Plan — trust-minimum enforcement and signed guest identities

Owner decisions D9–D11 are in `docs/SPEC-trust-minimums-and-guest-identities.md`. Follow strict
RED→GREEN per step. All paths are relative to `/home/alvaro/code-local/go/stash-box`.

## Step 1 — RED: trust floor in the directive

Create `internal/auth/trust_role_test.go`. It must fail first:

```go
func TestTrustMinimumRefusesAUserBelowTheFloor(t *testing.T) {
    // context with auth.ContextRoles = []models.RoleEnum{models.RoleEnumVote}
    // and auth.ContextTrustLevel = 0; config.C.AccessTiers[0].VoteMinLevel = 1.
    // auth.ValidateRole(ctx, models.RoleEnumVote) MUST return auth.ErrUnauthorized.
}
func TestTrustMinimumAcceptsAUserAtTheFloor(t *testing.T) { /* level 1, same context -> nil */ }
func TestBackgroundContextDoesNotInheritATrustFloor(t *testing.T) { /* no roles -> refused */ }
```

Run `go test ./internal/auth/ -run TestTrustMinimum -count=1`; expect RED naming the missing
behavior, not a compile typo in the fixture.

## Step 2 — GREEN: trust level in request context

- `internal/auth/authorization.go`: add `ContextTrustLevel` to the context key iota and
  `func TrustLevel(ctx context.Context) (int, bool)`. Add
  `func ValidateRoleWithTrust(ctx context.Context, role models.RoleEnum) error`:
  first call `ValidateRole`; then if a trust level is present, `gates.IsEnforced("vote_min_level"|
  "edit_min_level"|"upload_min_level")` for the mapped role, and the level is below
  `access.CurrentRules()`'s matching field, return `ErrUnauthorized`. Mapping:
  `VOTE→VoteMinLevel`, `EDIT→EditMinLevel`, `MODIFY→UploadMinLevel`. ADMIN and MODERATE are not
  floored here.
- `internal/api/directives.go`: `HasRoleDirective` calls `auth.ValidateRoleWithTrust`.
- `internal/api/server.go` `authenticateHandler`: after `getUserAndRoles`, if `u != nil`, call
  `fac.Trust().Level(ctx, u.ID)` once and store the int with `context.WithValue`. If the request
  used an API key and the level is below `access.CurrentRules().APIKeyMinLevel` with
  `gates.IsEnforced("api_key_min_level")`, answer 401 before `next.ServeHTTP`.
- `internal/gates/gates.go`: change `EnforcedBy` for the three min levels and `api_key_min_level`
  from `planned: ...` to the actual call site strings. DNA then reports them true without a second
  hand-maintained list.

Verify: `go test ./internal/auth/ ./internal/api/ -run 'TestTrustMinimum|TestAnonymousRead' -count=1`
and `go build ./...`.

## Step 3 — RED: guest cookie identity and vote

Create `internal/api/routes_guest_test.go` (unit) and
`internal/api/edit_guest_integration_test.go` (integration). Expected assertions:

- `guestToken(id)` is an HMAC of a random visitor id with `config.GetSessionStoreKey()`; a tampered
  value is refused by `guestFromRequest`.
- A request with a valid guest cookie and no user receives READ+VOTE roles in context only while
  `access.GuestWritesAllowed()` is true and `gates.IsEnforced("guest_writes")`.
- A guest vote writes exactly one `edit_votes` row with `user_id` NULL and `guest_id` set; a second
  vote on the same edit is refused and does not add a row; a vote on a different edit succeeds.
- `GET /dna.json` reports `enforcement.guest_writes: true` and
  `enforcement.guest_upload_quarantine: false`.

## Step 4 — GREEN: guest cookie and vote writer

- `internal/api/routes_guest.go`: `sb_guest` cookie, value `visitorID + "." + hex(HMAC(visitorID))`,
  HttpOnly/Lax/30 days. `POST /guest` mints or refreshes it and returns 204; `guestFromRequest`
  verifies HMAC in constant time and returns the visitor ID. Register the route in
  `internal/api/routes_root.go` before the SPA catch-all. No `users` row is ever created.
- `internal/api/server.go`: when `u == nil` and a valid guest cookie exists and guest writes are
  allowed, set `auth.ContextRoles` to `[READ, VOTE]` and `auth.ContextGuestID` to the visitor ID.
  A background context never gets this grant.
- Migration `148_guest_votes.up.sql`: `ALTER TABLE edit_votes ADD COLUMN guest_id TEXT;` and
  `CREATE UNIQUE INDEX edit_votes_edit_guest_id_idx ON edit_votes (edit_id, guest_id) WHERE guest_id IS NOT NULL;`
  Down migration drops the index and column. Regenerate the sqlc schema list and code.
- `internal/queries/sql/edit.sql`: add `CreateGuestEditVote` and `GetEditVoteByGuest` queries; keep
  the existing `CreateEditVote` unchanged so registered users are untouched.
- `internal/service/edit/service.go` `CreateVote`: if `currentUser == nil` and a guest ID exists,
  check `gates.IsEnforced("guest_writes") && access.GuestWritesAllowed()`; refuse if a vote by that
  guest already exists; otherwise insert with `user_id` NULL and `guest_id` set. Existing user path
  unchanged.
- `internal/gates/gates.go`: `guest_writes` `EnforcedBy` becomes
  `api.server + edit.CreateVote`. Leave `guest_upload_quarantine` and `moderation` planned.

Verify: `bash scripts/gen-sqlc-schema-list.sh && sqlc generate`, then
`go test -tags=integration -p 1 -count=1 ./internal/api/ -run 'TestGuest'`.

## Step 5 — full verification and deploy

```bash
go build ./... && go vet ./internal/auth/ ./internal/api/ ./internal/gates/ ./internal/service/edit/ ./internal/service/access/
go test -tags=integration -p 1 -count=1 ./...
```

Deploy uses the procedure in `docs/evidence/2026-11-28-deploy-config-diff.md`: backup first,
frontend build, Go 1.27.4 build on the host, atomic binary rename, restart, then the same three-arm
curl probe and browser walk. New checks after deploy:
- `POST /guest` sets `sb_guest`; a second guest vote on one edit is refused; `/dna.json` shows the
  newly true enforcement flags.

## Build status (2026-11-28)

Implemented in commits `36955ed6` (trust floors) and the guest-identity follow-up. Evidence:
- RED→GREEN: `TestTrustMinimumRefusesAUserBelowTheFloor` failed with
  `undefined: ContextTrustLevel / ValidateRoleWithTrust`, then passed after the context key and
  `ValidateRoleWithTrust` were added.
- `TestGuestCookieIsSignedAndTamperRefused` failed with `undefined: guestToken`, then passed after
  the signed cookie helper was added. `TestGuestVoteWritesOneRowAndRefusesADuplicate` failed at the
  first guest vote, then passed after the migration/query/service branch landed.
- Mutation arm on `TestCurrentEnforcementMatchesApprovedGates`: setting
  `vote_min_level` false made the test fail with `vote_min_level is not enforced`; restored and green.
- Stale premise updated: `config_graphql_test.go` used to assert vote_min_level was NOT enforced;
  D9 reverses that premise, so it now asserts enforced and `moderation` false.
  `access_explain_test.go` now expects the seven enforced gates.
- `go build ./...`, `gofmt -l`, `go vet` on affected packages: clean.
- `go test -tags=integration -p 1 -count=1 ./...`: exit 0, 69 ok packages, no FAIL.
- Frontend `node node_modules/vite/bin/vite.js build`: clean except the known chunk-size warning.
- Live walk exposed a real defect: guests have VOTE, so `eloMatchup` reached a resolver that assumed
  a registered user and panicked. RED test
  `TestEloMatchupRefusesAGuestClearlyInsteadOfPanicking` reproduced it; both Elo entry points now
  refuse guests by name. Elo stays account-only; edit votes remain the guest write surface.

## Non-goals / rejected alternatives

- Rejected: real `users` rows for guests (owner chose signed cookie, no DB user row).
- Rejected: resolving trust inside each GraphQL field (owner chose once per request).
- Deferred: GS-2 quarantine/fold and GS-5 juries (owner chose skip this pass).
