# SPEC — trust-minimum enforcement and signed guest identities (2026-11-28)

Status: **adopted, implemented and deployed** (2026-11-28). Plan:
`docs/plan/trust-minimums-and-guest-identities.md`. Verified by
`go test -tags=integration -p 1 -count=1 ./...` (exit 0, 69 ok packages), live curl probes and a
browser walk after deploy.

Owner decisions (clarify, 2026-11-28):
- D9: trust minimums are enforced in the existing `hasRole` directive using a per-request trust
  level resolved once. This reverses D2's "published-only" posture for the minimum levels.
- D10: GS-1 guest identities are signed cookies with no `users` row.
- D11: GS-5 juries are skipped this pass. The next summary must explain why a jury is useful beyond
  the owner+trusted moderation currently published.

## Problem

DNA publishes `vote_min_level`, `edit_min_level`, `upload_min_level` and `api_key_min_level`, and the
gate registry says `enforced: false`. A chooser can read claims the binary does not keep. Separately
`GuestWritesAllowed()` has no caller, so the open tier's guest-write promise is inert.

## Goals

1. Every published trust minimum has a refusal site in the request path, derived from the same
   current tier rules the DNA document publishes.
2. A guest is a signed cookie identity with no database user row, valid only while the active tier
   allows guest writes.
3. One guest can cast at most one vote per edit, identified by the signed cookie value, with no
   `users` row minted.
4. DNA's enforcement block follows the registry: min levels and guest writes become true when their
   callers exist; quarantine and jury moderation stay false.

## Non-goals

- No GS-2 quarantine/fold implementation, no jury/quorum/appeals, no guest uploads.
- No new trust-level formula; `trust.Service.Level` remains the source.
- No change to `public_access`, the age gate or the tier ladder.
- No guest identity for GraphQL reads; anonymous READ stays as shipped.

## Constraints

- Trust level is resolved once per HTTP request in `authenticateHandler`, not per GraphQL field and
  not per resolver. A background context has no trust level and receives no guest grant.
- Role mapping: `VOTE → VoteMinLevel`, `EDIT → EditMinLevel`, `MODIFY → UploadMinLevel`,
  API-key requests → `ApiKeyMinLevel`. ADMIN/MODERATE continue to bypass through role implication.
- Guest cookies use the same HMAC session key and tamper-refusal pattern as `sb_age`.
- Guest vote identity is stored in a new nullable `edit_votes.guest_id` column; `user_id` stays
  nullable and is NULL for guest votes.
- Refusal tests must assert the row was not written, not only the error.

## Success criteria

- A role-holding user at level 0 is refused VOTE/EDIT/MODIFY when the configured minimum is 1, and
  accepted at level 1. A mutation that is refused leaves no row behind.
- An API-key request below `api_key_min_level` is refused before any resolver runs.
- A valid guest cookie gets READ+VOTE roles only while `GuestWritesAllowed()` is true; a tampered
  cookie gets none. A guest vote writes one row with `user_id` NULL and `guest_id` set; a second vote
  on the same edit is refused; a third on another edit is allowed.
- `GET /dna.json` reports `enforcement.vote_min_level` etc. true and `moderation` /
  `guest_upload_quarantine` false.
- Full integration suite green; live three-arm probe still green after redeploy.
