# SPEC — access tiers and the instance DNA fingerprint (2026-11-28)

Status: **adopted, not implemented**. Owner decisions taken 2026-11-28; implementer-facing plan:
`docs/plan/access-tiers-and-instance-dna.md`. Owner-facing copy and decision record:
`~/secondbrain/10-Projects/2026-11-28-stash-box-access-tiers-and-instance-dna.md`.

## 0. Core thesis

This instance should be a **public catalogue with a gated contribution edge**. Openness is measured at
the write boundary, not the read boundary: anonymous visitors can always read metadata, while the
identity and privilege required to *change* the catalogue tighten as the number of people who write
each month grows. The current live behaviour is the opposite of this thesis and the change is a real
code change, not a config edit.

### Measured baseline (2026-11-28, before writing)

```
curl -X POST https://stashdb.polarisocial.xyz/graphql -d '{"query":"{ searchPerformers(term:\"a\") { count } }"}'
  -> {"errors":[{"message":"not authorized",...}]}
curl -X POST https://stashdb.polarisocial.xyz/graphql -d '{"query":"{ me { id } }"}'
  -> {"errors":[{"message":"not authorized",...}],"data":{"me":null}}
introspection __type(name:"StashBoxConfig"){fields{name}}
  -> host_url, require_invite, require_activation, ..., enable_genital_attributes
     (no public_access field in the deployed build)
```

`frontend/src/Main.tsx` also redirects every visitor without a user to `/login`. Both halves must
change; history (`10-Projects/stash-box-deployment-blocked.md`, 2026-10-04) records a previous deploy
where config was open and the frontend still redirected, and a guest favourite-field nil panic.

## 1. Decisions taken by the owner

| # | Decision |
|---|---|
| D1 | `mau` = distinct **accounts** with at least one **write** in the trailing 30 days. Guest writes and passive reads do not move the gate. |
| D2 | Anonymous metadata read stays public at **all** tiers. Only contribution tightens. |
| D3 | No-account (guest) writes exist **only** below 50 MAU, and are quarantined and capped there. |
| D4 | Account creation: open below 50; account without email verification at 50-199; invite/application at 200. |
| D5 | No mail transport is configured on this instance. Email verification stays configurable for other instances and defaults to **off**. |
| D6 | MAU, current tier, thresholds and the restrictions at every tier are published on the instance's DNA fingerprint so a reader can choose a server. |

### Decisions made by the implementer, recorded rather than left implicit

- **Do not add a second email switch.** `require_activation` (default `false`) already *is* the
  email-verification switch and drives the existing activation-token path. `email_required` would be a
  second source of truth. Implementation reused `config.GetMissingEmailSettings()` and made its
  existing check fatal in `cmd/stash-box/init.go`, naming `require_activation` and `email_host`.
- **Hysteresis:** tiers move up at 50 / 200 and down at or below 40 / 180, after 7 consecutive daily
  readings. Without this a site hovering on a threshold flaps weekly between guest-writes-on and off.
  A large drop walks both steps in one refresh rather than parking at tier 1 with zero writers.
- **DNA is a computed document, not a stored claim.** It has a canonical byte string and a sha256
  digest; `generated_at` sits outside the digest because an issued timestamp makes an unchanged
  corpus produce a new digest every run. This follows the suki `services/dna.rs` precedent.
- **The digest includes current MAU**, so it moves when the activity moves. That is intended: the
  fingerprint is a snapshot of this instance's posture, not a long-lived identity key.

## 2. Scope

### In scope

1. Public anonymous READ at the GraphQL role chokepoint and in the SPA route guard.
2. A daily MAU measurement and a persisted, hysteretic access tier.
3. Tier-driven contribution gates: registration mode, guest writes, vote/edit/upload/API-key levels,
   moderation mode.
4. A public `GET /dna.json` fingerprint carrying MAU, tier, thresholds and every tier's restrictions.
5. `getConfig` fields exposing `access_tier` and `mau` for the site's own UI.
6. Tests and a live probe for each tier.

### Explicitly out of scope

- Building GS-1/GS-2/GS-3/GS-5 from the estate standard (guest identities, consent cookie, the fold,
  juries). `docs/ROADMAP-guest-trust-governance.md` still records those as proposals. This change
  implements the **tier gate** those items will later read; it does not mint guest identities.
- Email delivery. No SMTP is configured here; `require_activation` stays false.
- A cross-instance server chooser UI. `/dna.json` is the input such a chooser would consume.
- Media hosting, aggregation, or any content-byte surface (removed 2026-10-15).
- Closing read access at any tier. D2 forbids it.

**Deployment blocker:** before `public_access: true` is enabled on the live instance, the adult
age-confirmation gate must exist. The plan places a minimal browser gate in Phase 1; if that step is
skipped, the other steps must not be deployed.

## 3. Definitions

- **Write** — a row inserted into one of three tables that already record human contribution:
  `edits` (submitted edit), `edit_votes` (cast vote), `trust_events` (trust-bearing action). One
  account counts once no matter how many rows it wrote. `edits.user_id IS NULL` after deletion is
  excluded, as are `[deleted user]` and roles containing `BOT`.
- **Window** — trailing 30 days from the daily run. The query and the published document carry the
  same `window_days` and `since`.
- **Tier 0 / open** — MAU < 50. Tier 1 / accounted — 50 <= MAU < 200. Tier 2 / trusted — MAU >= 200.
  Exit thresholds (40 / 180) only apply downwards and only after the dwell period.

## 4. The ladder

| Surface | Tier 0 (`open`, <50) | Tier 1 (`accounted`, 50-199) | Tier 2 (`trusted`, >=200) |
|---|---|---|---|
| Anonymous metadata read | yes | yes | yes |
| Registration | open, no key | account, no email verification | invite/application (`require_invite` forced) |
| Guest writes | yes, consent+age gated, quarantine, 1/day | no | no |
| Vote | guest + new account | account | TL2+ |
| Edit proposal | guest + new account, reviewed | account, reviewed until TL2 | TL2+ |
| Upload | quarantine, 1/day | account, first N quarantined | TL2/3 quota, reviewed |
| Write API key | TL0 with quota | TL2+ | TL3+ |
| Moderation | owner + 1-2 trusted | owner + 2-3 trusted | jury of 5 from TL3+, admin emergency only |
| Rate limits | generous, present | normal | tight |
| Age confirmation | required | required | required |
| Consent before write | required | required | required |

Constants at every tier: no public vote counts or per-user judgement counters; no content bytes;
one access-tier function read by the GraphQL chokepoint, the SPA guard, registration, and the DNA
endpoint. An allowlist of read paths, never a blocklist of write paths (28 write routes are
parameterised, so an exact-match blocklist fails — see the 2026-10-04 incident).

## 5. Config surface

| Key | Default | Meaning |
|---|---|---|
| `public_access` | `false` | Grant READ to an anonymous HTTP request. This instance sets `true`. Default false so an upgrade does not silently open other instances. |
| `access_tiers` | 3 rows | Ordered tier table (`up_at`, `down_at`, per-tier policy). Supersedes the flat keys below; see `SPEC-configurable-access-policy.md`. |
| `access.enabled` / `access.forced_tier` | `true` / `-1` | Compute normally, or pin one tier. |
| `access.activity_signal` / `access.window_days` / `access.dwell_days` | `writes` / `30` / `7` | MAU definition and hysteresis window. |
| `age_gate` | `interstitial` | Browser mechanism: `interstitial`, `sign_in` or `none`. |
| _(removed)_ `access_tier_1_at`, `access_tier_2_at`, `access_tier_1_exit_at`, `access_tier_2_exit_at`, `access_tier_dwell_days` | — | Original compiled flat thresholds. They no longer exist in code; unknown `access.*` keys are refused at load. |
| `require_activation` | `false` | Existing email-verification switch. This instance leaves it false; another instance sets true only with SMTP configured. Startup refuses true with empty `email_host`. |
| `require_invite` | `true` | Existing registration key. Tier 2 ORs it on regardless of this value. |
| `guest.mau_limit` | 500 | Estate standard's old cap. **Superseded for stash-box** by the tier thresholds; kept in the standard for other sites. |

## 6. Data model

Migration `146_access_tier_state` adds a singleton row:

```
access_tier_state(singleton BOOL PK CHECK(singleton), tier SMALLINT, mau BIGINT,
                  streak SMALLINT, observed_on DATE, computed_at TIMESTAMPTZ)
```

No table is added for DNA documents. The document is computed from this row plus config. No counter
is incremented at a mutation site: MAU is derived from rows the features already write.

## 7. DNA fingerprint (`GET /dna.json`)

Public JSON, registered before the SPA catch-all in `internal/api/routes_root.go`. Shape:

```
{
  "version": 1,
  "instance": "<host_url>",
  "digest": "sha256 of canonical_document",
  "document": "<compact canonical JSON string>",
  "generated_at": "<RFC3339, outside the digest>",
  "state": { "mau": 37, "since": "...", "window_days": 30, "active_tier": "open",
             "thresholds": {...} },
  "tiers": [ ...one restrictions object per tier... ]
}
```

Canonical document (the bytes behind `digest`) contains, in struct order: `version`, `instance`,
`window_days`, `mau`, `mau_definition`, `active_tier`, `thresholds`, `email_verification_required`,
`age_gate`, `consent_required`, and the full `tiers` restriction table. No maps are marshalled — Go
struct field order is the canonical order. `generated_at` is deliberately excluded.

Every figure carries its definition beside it, following `internal/service/metrics/metrics.go`:
a bare `mau` number would let two readers disagree about what counts.

## 8. Verification criteria

| Requirement | Evidence |
|---|---|
| Anonymous read works, `me` stays refused | live curl: `searchPerformers` returns a count; `me` returns `not authorized` |
| Guest no longer redirected on cold load | browser probe: anonymous `/` and `/performers` render, write nav absent |
| MAU counts writes only | integration test plants 3 writers in-window, 1 reader with only `last_api_call`, 1 bot, 1 old write; expects 3 |
| Hysteresis | table-driven unit test: up at 50/200, down at 40/180, no move before 7 days |
| Tier 2 closes registration | integration/unit: `validateInviteKey` refuses a nil key when `Current()==2` even with `require_invite=false` |
| DNA is canonical and public | unit test: two runs over unchanged state produce byte-identical documents and digests; live `curl /dna.json` returns 200 with `digest` and no auth |
| DNA cannot lie about restrictions | test asserts the published `tiers` table equals the single policy table the gates read |
| Email default off, configurable | unit test: default false; startup validation fails with both key names when `require_activation=true` and `email_host=""` |

## 9. Rejected alternatives

- **Close reads at 200.** Rejected by D2; the site's value is a public catalogue and the content
  plane is removed, so there are no bytes to protect by closing metadata.
- **A second `email_required` key.** Rejected: `require_activation` already has the reader and the
  activation path; a second key would be a switch whose value nothing enforces.
- **Pageview or `last_api_call` MAU.** Rejected by D1: passive traffic must not tighten the site.
- **Gate on a per-request fresh count.** Rejected: requires a DB query on every read and flaps. A
  daily job and one singleton row make the active tier stable and inspectable.
- **Store DNA snapshots.** Unnecessary for v1; nothing consumes drift history yet.

## 10. Decision log

2026-11-28 — owner decisions D1-D6 via clarify; implementer decisions on hysteresis, email switch
reuse, digest contents, and non-goals recorded above. The estate standard's `guest.mau_limit = 500`
is amended to 50/200 for this site only; the standard is not changed globally.

## 11. Build status (2026-11-28)

Implemented in commits `de8e954e` (state/query/DNA), `e22d9f77` (anonymous read, config, age gate),
`9742dbc9` (DNA endpoint and tier-2 invite gate), then generalised by `e6afb344` and `2dd0a035`:
the compiled three-row table was replaced by a file-backed ordered `access_tiers` list, activity
signals and age-gate mechanisms became configurable, and DNA publishes an `enforcement` block.
DNA, anonymous READ, the age cookie and `/dna.json` are green; the two DB-backed tests (writers-only
MAU and tier-2 invite enforcement) pass against `stashbox-pg-r074` on port 5436.

The integration suite as a whole is BLOCKED by a pre-existing duplicate migration number 100
(`100_bounty_pricing_audit.up.sql` and `100_performer_aliases_case_insensitive.up.sql`): golang-migrate
refuses to boot, so the DB-backed tests were run with the second file temporarily moved aside and
restored. Renumbering it is deliberately NOT part of this change: a live database may already have
version 100 applied and the rename needs an operator decision, not a side effect of a feature build.

