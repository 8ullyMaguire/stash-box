# SPEC — configurable access policy (2026-11-28)

Status: **adopted, implemented and deployed** (2026-11-28); follow-on D4–D8 implemented the same
day and shipped to `stashdb.polarisocial.xyz` after owner approval of the alias merge.
Commits `e6afb344`, `2dd0a035`, `1092692f` and the follow-on commit recorded in the plan; plan:
`docs/plan/configurable-access-policy.md`.
Owner decisions: `~/secondbrain/10-Projects/2026-11-28-stash-box-access-tiers-and-instance-dna.md`.

## 0. Problem

The access-tier feature shipped with six readable config keys and a compiled policy table. An
operator can move the thresholds but cannot change the ladder's shape, its names, its registration
modes, its guest policy, its trust minimums, its moderation model, its activity signal, its window,
its dwell rule, or its age-gate mechanism. Worse, `/dna.json` publishes trust minimums and a
moderation model that no code enforces. For an estate of independently administered instances that
is not a policy layer; it is one site's posture compiled into a binary.

## 1. Decisions taken by the owner

| # | Decision |
|---|---|
| D1 | Replace the flat threshold keys with one ordered `access_tiers` list. One authority, no migration: nothing has deployed these keys yet. |
| D2 | Keep trust minimums in DNA but mark them `enforced: false` until gates exist. Do not add DB reads to GraphQL directives in this change. |
| D3 | Make the age gate a configurable mechanism: `interstitial | sign_in | none`, default `interstitial`. No GraphQL age check in this change. |

## 2. Goals

1. Every policy row is file-backed with a compiled default. Changing a restriction is a config edit, not a rebuild.
2. The tier algorithm walks an arbitrary ordered list rather than two hardcoded indices.
3. Operators can disable tiering or pin a tier (`enabled`, `forced_tier`) for launch/incident handling; DNA publishes `tier_source`.
4. The activity signal and its window are named config values, and the published `mau_definition` is produced from the same enum the measurement dispatches on.
5. DNA publishes an `enforcement` block so a server chooser can distinguish enforced restrictions from aspirational ones.
6. Every new key has a reader and a file-backed test that loads a non-default value.

## 3. Non-goals

- Enforcing vote/edit/upload/API-key trust minimums. They stay published with `enforced: false`.
- Guest identities and quarantine enforcement (GS-1/GS-2). `guest_writes` stays a published, unenforced policy until the guest machinery calls `GuestWritesAllowed()`.
- A rule DSL, plugins, or arbitrary operators in config. The vocabulary is a closed set validated at load.
- An age check on GraphQL. `age_gate: sign_in` closes the browser surface only.
- Changing the D2 decision that anonymous metadata read stays public at every tier. `age_gate: sign_in` is an operator's explicit override of the browser half, and is visible in DNA.

## 4. Config surface

Replaces `access_tier_1_at`, `access_tier_2_at`, `access_tier_1_exit_at`, `access_tier_2_exit_at`,
`access_tier_dwell_days`:

```yaml
public_access: true
age_gate: interstitial          # interstitial | sign_in | none
access:
  enabled: true
  forced_tier: -1               # -1 = compute from MAU
  activity_signal: writes       # writes | api_activity | signups
  window_days: 30
  dwell_days: 7
access_tiers:
  - name: open
    up_at: 0
    down_at: 0
    anonymous_read: true
    registration: open          # open | account | invite
    guest_writes: true
    vote_min_level: 0
    edit_min_level: 0
    upload_min_level: 0
    api_key_min_level: 0
    moderation: owner+trusted   # owner | owner+trusted | jury
    guest_upload_quarantine: true
  - name: accounted
    up_at: 50
    down_at: 40
    ...
  - name: trusted
    up_at: 200
    down_at: 180
    ...
```

Defaults reproduce today's three-tier ladder exactly. `public_access` is unchanged and remains the
single switch for anonymous READ in the role chokepoint.

## 5. Validation (load-time, fatal, naming the key)

- 1 <= len(access_tiers) <= 16; tier 0 has `up_at: 0`; each later `up_at` strictly greater than the previous.
- For every tier after the first, `down_at < up_at`.
- Names non-empty and unique.
- `registration` in `open|account|invite`; `moderation` in `owner|owner+trusted|jury`; each min level 0..4.
- `window_days > 0`, `dwell_days > 0`, `forced_tier == -1` or within the list.
- `activity_signal` in `writes|api_activity|signups`; `age_gate` in `interstitial|sign_in|none`.
- Unknown keys under `access.` are refused, naming the key. A typo in a policy row is not silently the default.

## 6. Algorithm

`Boundaries[i] = { Up: tiers[i+1].up_at, Down: tiers[i+1].down_at }`, with one global `dwell_days`.

`CandidateTier(current, mau, boundaries)`:
  start at `current`; walk upward while `mau >= boundaries[next].Up`; then walk downward while
  `mau <= boundaries[next-1].Down`. A large drop reaches the correct tier in one refresh.

`Refresh`: measure MAU with the configured signal, compute the candidate, then apply
`forced_tier` if set (immediately, no dwell), otherwise apply the candidate after `dwell_days`
consecutive daily readings. `enabled: false` freezes the tier but still measures and publishes MAU.

`RegistrationClosed()` means "current tier is the last configured tier", not "current tier == 2".
`GuestWritesAllowed()` means "current tier's `guest_writes` and `public_access`".

## 7. Activity signals

| Value | Counted rows |
|---|---|
| `writes` | distinct non-bot accounts with a row in `edits`, `edit_votes` or `trust_events` inside the window. |
| `api_activity` | distinct non-bot accounts whose `users.last_api_call` is inside the window. Same signal the existing instance-metrics snapshot uses. |
| `signups` | distinct non-bot accounts created inside the window. |

`MAUDefinition(signal, window)` returns the one sentence published in DNA and stored in the state
snapshot. The measurement dispatcher and the definition read the same enum constant; there is no
second hand-written description.

## 8. DNA changes

`GET /dna.json` gains: `age_gate` from config, `activity_signal`, `window_days`, `boundaries`,
`tier_source` (`computed|forced|frozen`), `enforcement` (struct of booleans), and the full
configurable `tiers` table. The digest covers all of it. `generated_at` stays outside the digest.

## 9. Verification criteria

- File-backed: a temp config with `access.window_days: 7`, `age_gate: none` and a renamed tier loads to those runtime values; defaults unchanged when absent; `access.windowdays` fails at load naming the key.
- Algorithm: table test over three tiers, plus a four-tier synthetic list proving index 3 is reachable and that "last tier" closes registration.
- Signals: three DB-backed tests plant one row per signal and assert `AccessMAU` variants return expected counts.
- Gates: `GuestWritesAllowed` follows the configured row, not a hardcoded tier index; `RegistrationClosed` follows the last row.
- Age gate: three live handler tests — interstitial serves HTML, `none` calls next, `sign_in` redirects an anonymous request.
- DNA: digest stable twice over unchanged state; `enforcement.vote_min_level == false`; published `age_gate` equals config.

## 10. Rejected alternatives

- Keeping both old flat keys and the new list: two authorities that disagree silently. Nothing is deployed, so a clean replacement costs nothing.
- Enforcing trust minimums in GraphQL directives now: requires a DB read of the recomputed trust level in the directive layer, which is a larger change with its own failure modes. D2 chose honesty over scope.
- Allowing arbitrary tier names in policy logic: names are labels; gates must use positions, so arbitrary names are fine but unknown registration/moderation strings are not.
- A config key per policy field: dozens of keys, no way to add a tier without a code change.

## 11. Decision log

2026-11-28 — owner decisions D1-D3 by clarify. Implementer decision: keep `public_access` as the
single anonymous-read switch and let `age_gate: sign_in` be an explicit browser-surface override,
published rather than hidden.

## 12. Follow-on decisions (2026-11-28)

Owner: **NO** to a GraphQL age check. `age_gate` stays a browser/SPA mechanism; DNA describes it as
such. Owner also chose: renumber the duplicate migration 100 to 147, prepare a dry-run cleanup for
the 22 case-variant aliases, and **leave live data untouched**.

| # | Decision |
|---|---|
| D4 | The `enforcement` block is DERIVED from a gate registry. A gate is marked enforced by the package that actually refuses a request; DNA reports only that registry, so a deleted gate cannot keep advertising itself. |
| D5 | Reuse the EXISTING federation `instance_id` config key in DNA. Do not add a second identity key and do not default it to the hostname: the federation decision says an undeclared identity must be reported as undeclared. DNA publishes `instance_id` plus `identity_declared`. |
| D6 | Expose the full policy and enforcement through `StashBoxConfig` GraphQL so the client adapts to config instead of hardcoding the ladder. |
| D7 | Add `stash-box access explain` with `--mau N` dry-run: print signal, window, boundaries, current tier and which gates are enforced. It is an operator instrument, not a new gate. |
| D8 | A pinned tier carries `forced_tier_reason` and `forced_tier_until` (RFC3339). Validation refuses a pin without a reason and an expired pin is ignored. DNA publishes the reason and expiry. |

Non-goals for this follow-on: enforcing trust minimums, guest identities/quarantine, jury
moderation, a rule DSL, hot reload, or per-community policy. Those remain published or planned and
are listed in the handoff.

Verification added: registry mutation test (removing an enforced gate changes DNA), identity test
(digest changes across MAU while `instance_id` does not), GraphQL schema introspection plus a
resolver test, CLI dry-run test proving an MAU value selects a tier without touching the DB, and
config tests for pin reason/expiry.
