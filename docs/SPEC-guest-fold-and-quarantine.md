# SPEC — GS-2 fold and quarantine for signed guest votes (2026-11-28)

Status: **adopted, implemented and deployed** (2026-11-28). Plan:
`docs/plan/guest-fold-and-quarantine.md`. Full integration suite green: exit 0, 69 ok packages;
live `/dna.json` and curl/browser probes verified.

Owner decisions (clarify, 2026-11-28):
- D12: at activation, re-parent the guest's votes to the new account in one transaction. Grant
  tenure only, never score. Fail if the schema contains a `guest_id` column the fold does not handle.
- D13: quarantine means guest votes are held out of edit tallies until the guest registers and the
  votes fold. No curator approval step after fold.
- D14: GS-5 juries are dismissed altogether, not deferred. `moderation` stays published as false and
  no jury machinery will be built in this programme.

## Problem

GS-1 gave guests a signed cookie and one vote per edit. Those votes currently count immediately and
stay anonymous forever. The estate standard requires a guest's history to fold into a new account
without laundering trust, and requires quarantine on upload-capable sites.

## Goals

1. A guest vote is stored with `guest_id` and `user_id` NULL and is excluded from `countVotes` and
   every tally derived from it.
2. Account activation, in the SAME transaction that creates the user, re-parents all of that
   guest's votes to the new user and clears `guest_id`; the vote then counts normally.
3. The fold refuses to run if `information_schema` shows a `guest_id` column on a table it does not
   handle. It is idempotent: a second fold changes nothing.
4. No trust score, reputation, votes-received or level is credited by the fold.
5. DNA continues to report `moderation: false`; `guest_upload_quarantine` becomes true because guest
   contributions are now actually held until fold.

## Non-goals

- No guest uploads, no upload quota, no jury, no quorum, no appeal.
- No clearing of the stale `sb_guest` cookie at activation: a logged-in request ignores guest cookies
  entirely, so the stale cookie is inert and the fold is the tombstone that matters.
- No change to trust level computation.

## Constraints

- The fold must not credit trust. There is no call to the trust service in the fold path.
- A guest vote on an edit the new user already voted on is deleted rather than duplicated; both
  constraints remain satisfied.
- Quarantine is represented by `guest_id IS NOT NULL`; no second flag can drift from it.
- Tests must assert the vote is absent from the tally, not merely that a helper returns a number.

## Success criteria

- `countVotes` ignores a guest vote; after fold it counts it.
- Integration: guest vote → activation with the same guest cookie → row has new `user_id` and NULL
  `guest_id`; second fold is a no-op; a new `guest_id` column makes the fold refuse.
- Full integration suite green; live `/dna.json` reports `guest_upload_quarantine: true` and
  `moderation: false`; anonymous read and `me` probe unchanged.
