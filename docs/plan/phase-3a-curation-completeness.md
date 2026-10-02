# Plan — Phase 3a: curation completeness (spec §7.24.1–§7.24.10)

**Spec:** `docs/SPEC.md` §7.24 · **Intake review:** `docs/track/INTAKE-2026-10-01-curation-completeness.md`
**Written:** 2026-10-01 · **Scope:** §7.24.1–§7.24.10
Status: **Built, verified 2026-10-02.** All ten gates closed, one commit each, gate
number in the commit subject (§ Gate status below). §7.24.16 remains unbuilt; see
§ MIGRATION NUMBERS.

Scope here is §7.24.1 through §7.24.10 — the items that are cheap and
unblocking. §7.24.11 (preservation) is a separate phase and deliberately not
started, with one exception noted at the end.

---

> **MIGRATION NUMBERS: this phase's migrations start at 103, not 96.**
>
> The plan was written when `95_image_crops` was the newest migration. Phase 4
> (federation mesh) then landed 96–102 on the same branch, so the six numbers the plan
> assigns are taken. This phase's migrations are 103–108, in the plan's order:
>
> | Plan says | Actual | Adds |
> |---|---|---|
> | `96_field_verification_state` | **`103_field_verification_state`** | per-(entity, field) verified-unknown state |
> | `97_expected_totals` | **`105_expected_totals`** | sourced expected totals |
> | `98_lint_quest_definitions` | **`106_lint_quest_definitions`** | named detector registry + findings |
> | `99_fingerprint_corroboration` | **`108_fingerprint_demand`** | the demand table |
> | `100_bounty_pricing_audit` | **`109_field_completion_tiers`** | diminishing returns + the pricing audit |
> | `101_completion_field_weights` | *(not built)* | per-field marginal-gain weight |
> | (7.24.16, specced later) | **`110_trust_held_points`** | bounty escrow, exempt from decay |
> | *not in the plan* | **`104_widen_edit_operation`** | so `edits.operation` can hold VERIFY |
> | *not in the plan* | **`107_fingerprint_corroboration`** | a DOCUMENTED NO-OP — see below |
>
> **CORRECTED TWICE, 2026-10-01.** First: this table assigned 104 to `expected_totals`,
> and 104 was taken by `104_widen_edit_operation` — the migration that exists so a VERIFY
> edit can BE an edit, which is 7.24.1's own precondition and was landed first. A table that
> names an uncreatable file is worse than no table, so the allocation shifts by one.
>
> Second: the fingerprint pair did not land where planned, and the reason is a tooling
> constraint rather than a preference. **sqlc parses migrations in LEXICAL filename order
> while golang-migrate RUNS them numerically**, so `107_` sorted before `34_fingerprints` and
> sqlc modelled `scene_fingerprints` in its pre-34 shape — no `fingerprint_id`, no
> `fingerprints` table. Four view designs were tried and all four failed one tool or the
> other; the fifth (a TABLE) satisfied both. **`107_fingerprint_corroboration` is therefore a
> documented no-op whose only content is why `108` has to exist**, so the next person does
> not spend the cycle rediscovering it. Full reasoning is in the file.
>
> `101_completion_field_weights` is the one plan row still unbuilt, and it is deliberately
> NOT renumbered around: §7.24.2's expected totals (105) and §7.24.3's diminishing returns
> (109) both read the completion scorer, and the weights decide what each field is worth —
> so building them before the weights are settled would mean computing against a curve
> nobody has agreed to. The weights are 7.24.16-adjacent policy, and §7.24.16 is specced and
> planned but not built.


> Everything else in the plan stands as written. The two non-negotiable schema rules
> (96 nullable / 97 `source_id` NOT NULL) are unchanged and now apply to 103 and 105.

## Why this order

Not by the paste's "impact ÷ effort" ranking. By dependency: every item below
prices or measures a **gap**, and §7.24.1 and §7.24.2 are what a gap is measured
against. Building the work-item generator before the two things it counts would
mean generating quests against a denominator that does not exist.

---

## Migration

New migrations continue from `95_image_crops` (95 today). No existing migration is
edited — the fork's convention is append-only, and the harness re-runs every
migration on entry to any integration package, so a rewritten migration is a
different schema than the one the next branch will get.

| # | Adds | For |
|---|---|---|
| `96_field_verification_state` | per-(entity, field) verified-unknown state: `reason_code`, `asserted_by`, `asserted_at`, `source_id`. Nullable — absent means *missing*, present means *confirmed-absent*. | §7.24.1 |
| `97_expected_totals` | (entity_type, entity_id, total, source_id, asserted_by, asserted_at). CHECK total > 0. | §7.24.2 |
| `98_lint_quest_definitions` | named detector registry: `slug`, `description`, `enabled`. The SQL lives in `internal/queries/`, not in the row. | §7.24.4 |
| `99_fingerprint_corroboration` | view over `scene_fingerprints` — `scene_id`, `submission_count`, `algorithm_count`. Materialized on read; no table. | §7.24.6 |
| `100_bounty_pricing_audit` | records what a suggested price was, and whether the author overrode it. Feeds §7.24.3's calibration and is the evidence that the generator never wrote a bounty. | §7.24.3 |
| `101_completion_field_weights` | per-field marginal-gain weight, so "next-highest-value missing field" (§7.24.8) and lint pricing share one source. | §7.24.8 |

**Two schema rules that are not negotiable:**

1. **`96` is nullable and absence means missing.** A row is an *assertion*. If
   the column were NOT NULL, migrating an existing database would have to invent
   assertions, and every invented "unknown" would be a fact nobody verified.
2. **`97` requires `source_id` NOT NULL.** §7.24.2's whole rule is that an
   unsourced total silently deflates every completion score. Enforce it in the
   schema, not in a service that a future code path can forget.

---

## Services

All in `internal/service/`, all extending existing packages rather than adding new
ones. Named after what they touch.

| Package | Responsibility |
|---|---|
| `internal/service/edit` | the verified-unknown **write path**. An assertion is an edit, so it flows through the existing consensus machinery and earns trust like any other edit. This is the whole point of §7.24.1's adaptation. |
| `internal/service/completion` (new) | reads §7.7's completion factors, applies verified-unknown to suppress gaps, folds in `97` denominators when present. **One** definition of completion — §7.24.8's delta preview reads this and never recomputes. |
| `internal/service/lint` (new) | runs the `98` detectors, emits quest candidates. Also runs as a **validation pass over imports**, which is the higher-value half of §7.24.4. |
| `internal/service/fingerprint` (existing) | the §7.24.5 aggregation — hash + count only, thresholded — and the `99` corroboration view. |

**Explicitly not built in this phase:** a bounty generator. §7.24.3 makes the
formula a *suggestion to an authoring human*, and `100` records the override so the
"generator never reads `authored_quests`" invariant becomes checkable rather than
aspirational.

---

## Frontend

Pages under `frontend/src/pages/`, following the 18-page-dir convention already in
the tree.

- **Verification control** on the edit form: per-field "known unknown" with a
  reason-code dropdown. Not free text — §7.24.1's rule.
- **Completion panel**: score, the missing-field list ranked by marginal gain, and
  the §7.24.8 before/after delta preview.
- **Bounty authoring surface**: a price field pre-filled with the formula's
  suggestion, visibly marked as a suggestion, with the override recorded.
- **Fingerprint demand board**: hash + count only. **No scene, no user, no path
  column exists in this view and the API response must not carry one** — the
  temptation to add it later is the risk.
- **Lint quest board** and **review-queue aging view** (§7.24.10).

---

## §7.24.16 — the decaying balance

The last of the currency work, and the one that changes a number every other
section reads. `internal/service/trust` currently stores events and rolls them
up with no time dimension, so a balance earned years ago is indistinguishable
from one earned this week. This adds the time dimension and makes the rollup a
function of it.

**`[DB]` migration 109 — `held` is a column, not a new table.**

```sql
ALTER TABLE user_trust ADD COLUMN held_points INTEGER NOT NULL DEFAULT 0
    CONSTRAINT user_trust_held_points_non_negative CHECK (held_points >= 0);
```

`held_points` is the escrow for bounties this user has authored. It is a
column rather than a second table because it is one number with one owner and
one lifecycle; a table would buy nothing but a join. It is exempt from decay,
which is the rule that makes the single-pool decision coherent — see the
SPEC section on why a decayed balance must not be spendable.

Decay is **not** stored. It is computed from the last activity timestamp on
the existing rollup, so there is no nightly job, no sweep, and no way for a
stored balance and a computed one to disagree.

**`[BE]` `internal/service/trust/decay.go` — pure, and pure is the point.**

```go
// DecayedBalance is the balance after idle decay.
//
// Linear between the grace period and the full period, and zero outside it.
// A curve with a knee cannot be explained to a moderator whose number moved,
// so there isn't one.
func DecayedBalance(balance int, lastActivity time.Time, now time.Time, cfg DecayConfig) int
```

Arguments rather than package-level config reads, so the whole curve is
testable without a database and without touching global state. The caller
resolves the config and the clock.

`LevelForBalance(int) LevelEnum` is the one exported threshold curve, and
`DecayedBalance` is the only thing that produces the integer it takes. That
is the whole of "the level is derived, not stored".

**`[BE]` the rollup stops being a bare sum.** `user_trust` currently stores
`ApprovedEdits`, `RejectedEdits` and friends, and the level is computed from
the weighted sum of those. The balance becomes
`DecayedBalance(weightedSum, lastActivity)`, and the level comes from that.
A user whose last activity was five months ago reads as Level 0 on every
surface, including the ones that never touch a quest or a bounty.

**`[CFG]` two new settings, validated against each other.**

```go
TrustDecayGraceDays int  // default 30
TrustDecayFullDays  int  // default 120
```

A full period at or below the grace period is refused at startup rather than
silently meaning "either no decay or instant zero" — the same fail-loud rule
`config.GetVoteApplicationThreshold()`'s callers already rely on.

**What is deliberately NOT built.** No scheduled decay job, because decay is
computed at read time and a job would be a second source of truth that can
disagree with the first. No notification for "your balance decayed" — it is
visible on the user's own trust page and a notification for it would be an
urge to farm.

**Gates.**

1. **An idle contributor's balance falls, and reaches zero at the full
   period.** A curator with a 2000-point balance, last active 150 days ago,
   reads as zero. Not "reads lower" — reads as zero, because that is what
   the rule says.
2. **Decay starts at the grace period, not before.** At 29 days idle the
   balance is untouched; at 31 it has fallen. A test that only checks the
   endpoints passes against a rule that began decaying immediately.
3. **The level follows the decayed balance, and cannot disagree with it.**
   Balance in Level 1's range with 200 days idle gives Level 0. There is no
   stored level to be stale, which is the point.
4. **Decay touches no history.** An applied edit stays applied and stays
   attributed after its author has decayed to zero; a solved identification
   stays solved. Assert on the edit row, not on the author's level.
5. **Held points do not decay.** A user with 500 spendable and 800 held,
   idle 150 days, has 0 spendable and 800 held. The bounty they funded is
   still funded.
6. **A bounty whose held balance no longer covers its price closes with a
   reason.** The alternative — silently underfunded — is what this gate
   exists to prevent.
7. **A bounty costs the author held points, not spendable points at
   settlement.** Held is reserved at authoring time; the transfer moves it.
   So an author cannot spend the same points twice, which is the double-spend
   a single balance invites.
8. **A rejected bounty returns its held points to the spendable balance,
   where they then decay normally.** Refunding into an exempt balance would
   be a way to make decay meaningless.

**Firewall, inherited not invented.** A bounty pays for WORK, never for a
position: §7.20's rule, and §7.24.3's authored-only rule. A vote XP is for
the vote (plan gate 9). A verified-unknown earns nothing (§7.24.1). Nothing
in this section may pay for the OUTCOME of a judgement, and gate 3 of the
existing list is the model.

**Migration numbering.** 109, following 108_completion_field_weights. Phase
3a now occupies 103–109 and no existing migration is edited — the harness
replays every one on entry to any integration package, so a rewritten
migration is a different schema than the next branch receives.


## Definition of done — behavioral gates

Each gate is a test, not a claim. Where a firewall is involved, the test is
written as an observation a reader can check.

1. **A verified-unknown edit flows through consensus.** Assert it via the normal
   edit path as a non-moderator, confirm it lands `pending`, vote it, confirm
   applied. If it applies without a vote, the wrong write path was used.
2. **A verified-unknown suppresses its gap in the completion score.** Take an
   entity at 62%, assert birthdate unknown with reason `not_publicly_knowable`,
   confirm the score does not fall and the gap leaves the missing list. Then
   assert with reason `not_yet_looked` and confirm the gap **stays** — the two
   reason codes are different facts and this is the test that proves it.
3. **No XP for a self-affirming assertion.** Same user asserts unknown on an
   entity they just edited; confirm zero XP. (Firewall: the cheapest-farm rule.)
4. **An unsourced expected total is rejected at the schema.** Attempt the insert
   without `source_id`; expect a constraint violation, not a service error.
5. **Lint alias collisions emit quests and never merge.** Run the alias-collision
   detector over a colliding pair; confirm a quest row and confirm both performers
   still exist separately. (Firewall: no auto-merge.)
6. **The fingerprint demand API returns no locator.** Call it, assert the response
   contains a hash and a count and **no** scene id, user id, or path — assert by
   marshalling the response and checking the field set, not by reading the UI.
7. **The bounty generator does not exist.** `100_bounty_pricing_audit` must have
   a row per authored bounty with a `suggested_price` and `final_price`; a row
   whose `authored_by` is NULL fails the build. (Firewall: a bounty needs a
   promisor.)
8. **Diminishing returns hold.** Two users complete the same (entity, field) gap;
   confirm the second payout is strictly less than the first.
9. **Review-queue XP pays for the vote, not the outcome.** Vote "no" on an old
   pending edit and confirm XP was still paid. (Firewall: §7.20's rule, third
   section.)
10. **Webhook events fire.** Complete an authored bounty; assert a
    `webhook_deliveries` row with the new `event_type` and a payload that carries
    no user content beyond the public entity name.

---

## Gate status -- all ten closed, 2026-10-02

Each gate below was closed by exactly one commit, named for the gate it closes, and each
claim is a TEST rather than a reviewer's judgement. The gate number is in the commit subject
so `git log --grep` maps gate to change without a table to maintain.

| Gate | Claim | Commit |
|---|---|---|
| 1 | A verified-unknown edit flows through consensus | `a071d87b` |
| 2 | A verified-unknown suppresses its gap, and the two reason codes differ | `cf5c18e6` |
| 3 | No XP for a self-affirming assertion | `ea489150` |
| 4 | An unsourced expected total is rejected at the schema | `239a44ab` |
| 5 | Lint alias collisions emit quests and never merge | `99244788` |
| 6 | The fingerprint demand API returns no locator | `3d7ce187` |
| 7 | A bounty needs a promisor; the pricing audit has a row per bounty | `39ff17a6` |
| 8 | Diminishing returns hold | `39ff17a6` |
| 9 | Review-queue XP pays for the vote, not the outcome | `0a535c9f` |
| 10 | Webhook events fire, with no user content in the payload | `bf9d3a6b` |

SPEC §9's own five gates (unit green, codegen reproducible, integration suite, linter) are
unchanged and still binding; see below for the linter's status.

### What closing gate 10 actually required

The gate reads like an emit, and it was not. `webhook.Service` was already fully built --
Create with a one-time secret, HMAC signing, bcrypt hashes, SSRF validation re-resolved on
every delivery attempt, retry backoff, and a `FOR UPDATE SKIP LOCKED` claim so two instances
cannot both take a row. All of it correct, and none of it reachable: nothing constructed the
service, nothing called `Enqueue`, nothing called `Dispatch`. The feature was BUILT AND DEAD,
which is worse than absent -- a reader of the code sees a complete implementation and
concludes the feature works. So the gate needed three things, and only the first is an emit:

1. `award.QuestCompletion` announces the completion, inside the function and after both
   trust events are recorded, so a webhook outage cannot un-finish a quest.
2. `Factory.Award` attaches the webhook service. Without this the enqueue has no service and
   logs an error per completion -- built but unreachable.
3. `cron.dispatchWebhooks` drains the queue at `@every 1m`. Without this a subscriber
   registers, receives no error, and is never called, which for a notification feature is
   the worst outcome available because it looks like working.

A shipped SQL bug blocked all of it, and it is why the feature had no coverage:
`ListWebhookEndpointsForEvent` read `event_types && ARRAY[$1]::TEXT[]`, which makes
PostgreSQL infer `$1` as TEXT and cast it to a one-element array, so pgx received OID 25
where sqlc had generated a `[]string`. Syntactically valid, generates cleanly, and fails only
when the statement runs -- as an enqueue that finds no subscribers, which reads as "nobody
subscribed" rather than as a type error. It is now a cast on the PARAMETER, matching what
`site_directory.sql` already does correctly. See the comment in the query.

### The two plan rows still unbuilt

`101_completion_field_weights` is deliberately NOT renumbered around. Sections 7.24.2's
expected totals (105) and 7.24.3's diminishing returns (109) both read the completion scorer,
and the weights decide what each field is worth -- so building them before the weights are
settled would mean computing against a curve nobody has agreed to. 7.24.16 (the decaying
balance, and the weights' natural home) is SPECCED AND PLANNED but not built: see its own
section above.

The `backup` command (section 7.24.11's one item this phase takes on) was NOT built when
this table was written; it now is. `cmd/backup` and `internal/backup` landed 2026-10-02
(`1f55bbf1` snapshot package, `555c47a3` the command, `a67abcef` the restore drill,
`3721d69e` SPEC §9) with its own plan and status. One claim from that work is still open:
the dump path is verified by REFUSAL, not by success, because `pg_dump` is 16 here and the
server is 18.

So of the two items this section listed, one is now closed and one remains: 7.24.16.

---

## The one exception to the phase split

~~`cmd/` contains only `sdbimport` and `stash-box`. **There is no backup command.**~~
**Built 2026-10-02.** `cmd/` now also holds `backup`, and `scripts/backup-drill.sh` is the
CI job this section asked for.

§7.24.11's backup-and-restore drill is the only §7.24.11 item that does not wait
for the preservation phase, because every other preservation claim in that
section is untestable until a consistent snapshot can be taken and restored.

Scope it narrowly and start it early: a `backup` command producing a consistent
DB + image-store snapshot with checksums, plus a CI job that restores it and runs
the suite. Nothing else from §7.24.11 is in scope for this phase.

---

## Gates from `docs/SPEC.md` §9

Unchanged and still binding:

- unit suite green (`go test $(go list ./... | grep -vE 'internal/image$')`)
- codegen reproducible and clean (`sqlc` + `gqlgen`, empty `git status`)
- integration suite requires `POSTGRES_DB=postgres://postgres:***@127.0.0.1:5432/stash-box-test?sslmode=disable` and the OpenEXR 3.5 install noted in §2.4
- `make lint` — currently unavailable (§2.8), so record that rather than skipping it

## Traps paid for

- **Do not edit an existing migration.** The harness re-runs all of them on entry
  to any integration package, so a rewritten migration silently changes the
  schema every later branch receives.
- **`cmd/sqlc` generated code is committed.** After changing `internal/queries/`,
  run both generators and commit the output, or the build breaks for whoever
  picks it up.
- **A nullable verification column is the design, not a shortcut.** Making it
  NOT NULL later means backfilling assertions nobody made.